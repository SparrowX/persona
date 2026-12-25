import Foundation
import PersonaWire
import TasksKernel

public actor TaskWorkspaceClient {
    public nonisolated let manager: TaskManagerID
    private let transport: TaskTransport
    private let prefix = ["modules", "task-workspace"]

    public init(transport: TaskTransport, manager: TaskManagerID) {
        self.transport = transport
        self.manager = manager
    }

    public func board(query: TaskWorkspaceBoardQuery = .init()) async throws -> TodoBoardProjection {
        try await transport.request(prefix + ["board"], manager: manager, query: query.queryItems)
            .decode(TodoBoardProjection.self)
    }

    public func reorganize(_ input: TaskWorkspaceReorganizeRequest) async throws -> TaskWorkspaceReorganizeResult {
        let body = try JSONEncoder().encode(input)
        return try await transport.request(prefix + ["reorganize"], method: "POST", manager: manager, body: body)
            .decode(TaskWorkspaceReorganizeResult.self)
    }

    /// Read-only Direction OKR board (`GET /api/v1/modules/task-workspace/okr/directions/{id}`).
    /// Default query omits `presentation=view` so zero custom row data is transferred until opted in.
    public func directionOKRBoard(
        directionID: ConversationID,
        query: DirectionOKRBoardQuery = .init()
    ) async throws -> DirectionOKRBoard {
        try await transport.request(
            prefix + ["okr", "directions", directionID.rawValue],
            manager: manager,
            query: query.queryItems
        ).decode(DirectionOKRBoard.self)
    }
}
