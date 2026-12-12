import PersonaWire

/// Message actions registered by the iOS transcript host.
public enum MessageFooterPlacement: String, CaseIterable, Sendable {
    case copy = "core/message.copy"
    case fork = "core/message.fork"
    case quote = "core/message.quote"
    case translate = "core/message.translate"
    case turnUsage = "core/message.turn-usage"
    case forward = "core/message.forward"
    case shareImage = "core/message.share-image"
    case star = "core/message.star"
    case edit = "core/message.edit"
    case selectText = "core/message.select-text"
    case rewindConversation = "core/message.rewind-conversation"
    case rewindCode = "core/message.rewind-code"
    case delete = "core/message.delete"

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/message.footer"), entries: Set(allCases.map(\.id))
    )
}

/// Optional controls registered by the iOS composer. Input, Send and Stop belong to the host.
public enum ComposerActionPlacement: String, CaseIterable, Sendable {
    case openAttachments = "core/composer.open-attachments"
    case model = "core/composer.model"
    case dictation = "module/voice/dictation"
    case expand = "core/composer.expand"
    case attachLocal = "core/composer.attach-local"
    case referenceFile = "core/composer.reference-file"
    case referenceSession = "core/composer.reference-session"

    public var id: UIPlacementID { UIPlacementID(rawValue) }

    public var defaultVisibility: UIPlacementVisibility {
        switch self {
        case .openAttachments, .model, .dictation, .expand: .pinned
        case .attachLocal, .referenceFile, .referenceSession: .more
        }
    }

    public static let region = UIPlacementRegion(
        id: UIPlacementRegionID("core/composer.actions"), entries: Set(allCases.map(\.id)),
        entryVariants: [model.id: Set(ComposerModelVariant.allCases.map(\.id))]
    )
}

/// The native model menu stays in the composer. An unfamiliar slot or face uses the original button.
public enum ComposerModelVariant: String, CaseIterable, Sendable {
    case full, compact

    public var id: UIPlacementEntryVariantID { UIPlacementEntryVariantID(rawValue) }

    public init(in placement: UIPlacementProjection?) {
        guard let entry = placement?.entries.first(where: { $0.id == ComposerActionPlacement.model.id }),
              entry.slot == nil || entry.slot == UIPlacementSlotID("in-composer"),
              let variant = entry.variant.flatMap({ Self(rawValue: $0.rawValue) }) else {
            self = .full
            return
        }
        self = variant
    }
}

/// The iPhone's optional bottom bar destination. The host always supplies the primary tabs.
public enum PhoneTabPlacement {
    public static let messages = UIPlacementID("core/navigation.phone-messages")
    public static let region = UIPlacementRegion(id: UIPlacementRegionID("core/navigation.mobile-tab-bar"), entries: [messages])
}
