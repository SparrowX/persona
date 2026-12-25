import Foundation

// Confirmation rules for the task-plan permission preview (`PlanPermissionsWire.swift` is generated from
// schema/wire/plan-permissions.schema.json, so the hand-written rule lives here beside it).
//
// U1: what the owner sees is what they approve. The generated decoder fills a missing `revision` with "", and a
// preview row can carry only whitespace on the wire, so confirmation must treat both as missing and refuse
// fail-closed. The web card (`AssistantPlanCard.tsx`) checks `p.owner_confirmable && p.revision && ...` and the hub
// (`permconfirm/owner_confirm.go`) requires the submitted revision to equal the fresh preview's revision.
public extension TaskPermissionPreview {
    /// The preview revision the owner may confirm: the row's revision when it has a non-whitespace character, nil
    /// when it is empty, whitespace-only or omitted on the wire. Such a row can never be counted as owner-confirmed.
    nonisolated var confirmableRevision: String? {
        revision.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : revision
    }
}
