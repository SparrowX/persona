import Foundation
import Observation
import PersonaWire
import TasksKernel

/// Strict identity fence for a Direction OKR read-only board session.
/// Changing any component (logged-in account/Hub, Manager, direction, or tenure) immediately
/// resets cached board and custom presentation state and discards in-flight responses.
public struct DirectionOKRScope: Equatable, Hashable, Sendable {
    public let accountID: String
    public let manager: TaskManagerID
    public let directionID: ConversationID
    public let tenureID: String?

    public init(
        accountID: String,
        manager: TaskManagerID,
        directionID: ConversationID,
        tenureID: String? = nil
    ) {
        self.accountID = accountID
        self.manager = manager
        self.directionID = directionID
        let trimmed = tenureID?.trimmingCharacters(in: .whitespacesAndNewlines)
        self.tenureID = trimmed?.isEmpty == false ? trimmed : nil
    }
}

/// Read-only state store for one Direction's OKR board and opt-in custom presentation (#41219).
///
/// P3 compliance: all stored property initializers and `init()` are trivial with no calls or side effects.
@MainActor
@Observable
public final class DirectionOKRStore {
    public private(set) var scope: DirectionOKRScope? = nil
    public private(set) var board: TaskLoadState<DirectionOKRBoard> = .idle
    public private(set) var isUnavailable = false

    // Opt-in custom presentation state (collapsed by default).
    public private(set) var presentationExpanded = false
    public private(set) var presentation: DirectionOKRPresentationView? = nil
    public private(set) var presentationLoaded = false
    public private(set) var presentationLoading = false
    public private(set) var presentationError: (any Error)? = nil
    public private(set) var anchor: DirectionOKRPresentationAnchor? = nil
    public private(set) var drift: DirectionOKRPresentationDrift? = nil
    public private(set) var renderDecision: DirectionOKRPresentationRenderDecision? = nil
    public private(set) var pageRange: DirectionOKRPresentationPageRange? = nil

    @ObservationIgnored private var client: TaskWorkspaceClient? = nil
    @ObservationIgnored private var boardRequestID = 0
    @ObservationIgnored private var presentationRequestID = 0
    @ObservationIgnored private var activeTenureID: String? = nil

    public init() {}

    /// Binds the store to a new scope/client. Any change in direction, account, manager, or tenure
    /// synchronously clears all cached board and presentation state and fences off late replies.
    @discardableResult
    public func setScope(_ nextScope: DirectionOKRScope?, client nextClient: TaskWorkspaceClient?) -> Bool {
        guard nextScope != scope else {
            if nextClient != nil {
                client = nextClient
            }
            return false
        }
        reset()
        scope = nextScope
        client = nextClient
        return true
    }

    /// Loads the compact scalar OKR board without `presentation=view`.
    public func loadBoard() async {
        guard let currentScope = scope, let currentClient = client else { return }
        boardRequestID &+= 1
        let reqID = boardRequestID
        let previous = board.value
        board = .loading(previous: previous)

        do {
            let fetched = try await currentClient.directionOKRBoard(
                directionID: currentScope.directionID,
                query: DirectionOKRBoardQuery(
                    tenureID: currentScope.tenureID,
                    includePresentation: false
                )
            )
            guard reqID == boardRequestID, scope == currentScope else { return }
            isUnavailable = false
            reconcileResolvedTenure(fetched.tenureID)
            board = .loaded(fetched)
        } catch {
            guard reqID == boardRequestID, scope == currentScope else { return }
            if Task.isCancelled || error is CancellationError {
                board = previous.map(TaskLoadState.loaded) ?? .idle
                return
            }
            if isDirectionOKRUnavailable(error) {
                markUnavailable()
                return
            }
            board = .failed(error, previous: previous)
        }
    }

    /// Manual refresh: reloads scalar board (and latest snapshot page 1 if presentation is expanded).
    public func refresh() async {
        if presentationExpanded {
            await loadPresentationPage(page: 1, pinAnchor: false)
        } else {
            await loadBoard()
        }
    }

    /// Progressive disclosure toggle for the custom presentation area.
    /// Collapsing stops any in-flight presentation load; expanding triggers the opt-in `presentation=view&page=1` read.
    public func togglePresentation() async {
        let next = !presentationExpanded
        presentationExpanded = next
        if next {
            if !presentationLoaded && !presentationLoading {
                await loadPresentationPage(page: 1, pinAnchor: false)
            }
        } else {
            presentationRequestID &+= 1
            presentationLoading = false
        }
    }

    /// Navigates to a 1-indexed page pinned to the current snapshot's `observation_id`.
    public func goToPage(_ targetPage: Int) async {
        guard targetPage >= 1, !presentationLoading else { return }
        await loadPresentationPage(page: targetPage, pinAnchor: true)
    }

    /// Clears drift and loads page 1 of the latest authoritative snapshot without a pinned `observation_id`.
    public func reloadLatestPresentation() async {
        await loadPresentationPage(page: 1, pinAnchor: false)
    }

    /// Synchronously clears all state and fences off any in-flight requests.
    public func reset() {
        boardRequestID &+= 1
        presentationRequestID &+= 1
        board = .idle
        isUnavailable = false
        activeTenureID = nil
        resetPresentationOnly()
    }

    // MARK: - Private

    private func loadPresentationPage(page: Int, pinAnchor: Bool) async {
        guard let currentScope = scope, let currentClient = client else { return }
        presentationRequestID &+= 1
        let reqID = presentationRequestID
        presentationLoading = true
        presentationError = nil

        let pinned = pinAnchor ? anchor : nil
        let effectiveTenure = currentScope.tenureID ?? activeTenureID

        do {
            let fetched = try await currentClient.directionOKRBoard(
                directionID: currentScope.directionID,
                query: DirectionOKRBoardQuery(
                    tenureID: effectiveTenure,
                    includePresentation: true,
                    page: max(1, page),
                    observationID: pinned?.observationID
                )
            )
            guard reqID == presentationRequestID, scope == currentScope else { return }

            isUnavailable = false
            presentationLoading = false
            presentationLoaded = true
            presentationError = nil

            let incoming = fetched.presentation

            // Detect snapshot or layout drift on pinned pagination without mixing batches.
            if pinAnchor, let pinned,
               let detected = DirectionOKRPresentationDrift.detect(anchor: pinned, incoming: incoming) {
                drift = detected
                return
            }

            // If tenure changed on an unpinned refresh, keep scalar + presentation consistent.
            if !fetched.tenureID.isEmpty {
                activeTenureID = fetched.tenureID
            }
            board = .loaded(fetched)
            drift = nil
            presentation = incoming
            if let incoming, incoming.status == .active {
                renderDecision = DirectionOKRPresentationValidator.evaluate(incoming)
                pageRange = DirectionOKRPresentationPageRange.compute(from: incoming)
                anchor = pinAnchor ? (pinned ?? DirectionOKRPresentationAnchor.extract(from: incoming))
                    : DirectionOKRPresentationAnchor.extract(from: incoming)
            } else {
                renderDecision = nil
                pageRange = nil
                anchor = nil
            }
        } catch {
            guard reqID == presentationRequestID, scope == currentScope else { return }
            presentationLoading = false
            if Task.isCancelled || error is CancellationError { return }
            if isDirectionOKRUnavailable(error) {
                markUnavailable()
                return
            }
            presentationError = error
        }
    }

    private func reconcileResolvedTenure(_ resolvedTenure: String) {
        guard !resolvedTenure.isEmpty else { return }
        if let previous = activeTenureID, previous != resolvedTenure {
            resetPresentationOnly()
        }
        activeTenureID = resolvedTenure
    }

    private func markUnavailable() {
        boardRequestID &+= 1
        presentationRequestID &+= 1
        isUnavailable = true
        board = .idle
        activeTenureID = nil
        resetPresentationOnly()
    }

    private func resetPresentationOnly() {
        presentationRequestID &+= 1
        presentationExpanded = false
        presentation = nil
        presentationLoaded = false
        presentationLoading = false
        presentationError = nil
        anchor = nil
        drift = nil
        renderDecision = nil
        pageRange = nil
    }
}
