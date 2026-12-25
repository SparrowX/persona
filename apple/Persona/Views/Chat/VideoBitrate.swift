import Foundation

/// The fallback spends the available bits on the whole clip, including sound.
nonisolated struct VideoBitrate {
    let video: Int
    let audio: Int

    init?(seconds: Double, limit: Int64, hasAudio: Bool) {
        guard seconds.isFinite, seconds > 0, limit > 0 else { return nil }
        // Leave room for MP4 tables and variation in the encoder's average rate.
        let total = Double(limit) * 8 * 0.9 / seconds
        audio = hasAudio ? (total >= 800_000 ? 128_000 : 64_000) : 0
        let available = total - Double(audio)
        guard available >= 100_000 else { return nil }
        video = Int(min(available, 8_000_000))
    }

    /// Keep the source aspect and never upscale. Use fewer pixels at lower rates
    /// so movement remains legible. H.264 with 4:2:0 chroma needs even dimensions.
    func dimensions(for source: CGSize, fps: Float) -> CGSize? {
        guard source.width.isFinite, source.height.isFinite, source.width >= 2, source.height >= 2 else { return nil }
        let frames = fps.isFinite && fps > 0 ? Double(fps) : 30
        let pixels = Double(video) / (frames * 0.07)
        let scale = min(1, 1920 / max(source.width, source.height), sqrt(pixels / (source.width * source.height)))
        let width = floor(source.width * scale / 2) * 2
        let height = floor(source.height * scale / 2) * 2
        guard width >= 2, height >= 2 else { return nil }
        return CGSize(width: width, height: height)
    }
}
