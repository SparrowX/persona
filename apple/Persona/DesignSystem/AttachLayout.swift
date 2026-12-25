import CoreGraphics

/// The 「+」 panel's (`AttachSheet`) sizes that depend on the screen: its tab bar's width and the grid's cell.
nonisolated enum AttachLayout {
    static func initialWidth(safeWidth: CGFloat, boundsWidth: CGFloat) -> CGFloat {
        safeWidth > 0 ? safeWidth : max(0, boundsWidth)
    }

    static func reopenWidth(current: CGFloat, lastSeed: CGFloat, nextSeed: CGFloat) -> CGFloat? {
        guard nextSeed > 0, current <= 0 || lastSeed != nextSeed || current > nextSeed else { return nil }
        return nextSeed
    }

    static func barWidth(width: CGFloat) -> CGFloat {
        min(Theme.Attach.barWidth, max(0, width - Theme.Attach.barInset * 2))
    }

    /// The grid's cell side: `columns` across `width`, `Theme.Attach.gridSpacing` apart, rounded down to the pixel of a
    /// screen `scale` times the point. Every cell, the camera's too, is this square.
    static func cell(width: CGFloat, columns: Int = Theme.Attach.columns, scale: CGFloat = 3) -> CGFloat {
        guard width > 0, columns > 0, scale > 0 else { return 0 }
        let side = (width - Theme.Attach.gridSpacing * CGFloat(columns - 1)) / CGFloat(columns)
        return (max(0, side) * scale).rounded(.down) / scale
    }
}
