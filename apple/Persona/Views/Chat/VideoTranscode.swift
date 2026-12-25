import AVFoundation

extension VideoPrep {
    nonisolated static var compressionError: APIError {
        APIError(status: 0, message: String(localized: "This video can't be compressed"))
    }

    /// Keep the reader, writer and sample buffers in one background task.
    @concurrent static func transcode(_ url: URL, to out: URL, budget: Int64,
                                      progress: @escaping @Sendable (Double) -> Void) async throws {
        try Task.checkCancellation()
        let asset = AVURLAsset(url: url)
        let duration = try await asset.load(.duration)
        guard let video = try await asset.loadTracks(withMediaType: .video).first,
              duration.seconds.isFinite, duration.seconds > 0 else { throw compressionError }
        let audio = try await asset.loadTracks(withMediaType: .audio)
        guard let rate = VideoBitrate(seconds: duration.seconds, limit: budget, hasAudio: !audio.isEmpty)
        else { throw Failure.tooLong }
        let (source, fps, orientation) = try await video.load(.naturalSize, .nominalFrameRate, .preferredTransform)
        guard let size = rate.dimensions(for: source, fps: fps) else { throw compressionError }
        try Task.checkCancellation()

        let reader = try AVAssetReader(asset: asset)
        let writer = try AVAssetWriter(outputURL: out, fileType: .mp4)
        writer.shouldOptimizeForNetworkUse = true
        let frames = AVAssetReaderTrackOutput(track: video, outputSettings: [
            kCVPixelBufferPixelFormatTypeKey as String: kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
        ])
        frames.alwaysCopiesSampleData = false
        let picture = AVAssetWriterInput(mediaType: .video, outputSettings: [
            AVVideoCodecKey: AVVideoCodecType.h264,
            AVVideoWidthKey: Int(size.width), AVVideoHeightKey: Int(size.height),
            AVVideoScalingModeKey: AVVideoScalingModeResizeAspect,
            AVVideoCompressionPropertiesKey: [AVVideoAverageBitRateKey: rate.video]
        ])
        // Rotation and mirroring stay in the track matrix. Its offsets are in display pixels.
        var transform = orientation
        let bounds = CGRect(origin: .zero, size: size).applying(orientation)
        transform.tx -= bounds.minX
        transform.ty -= bounds.minY
        picture.transform = transform

        var tracks: [(output: AVAssetReaderOutput, input: AVAssetWriterInput, hasSamples: Bool)] = [(frames, picture, false)]
        if !audio.isEmpty {
            let sound = AVAssetReaderAudioMixOutput(audioTracks: audio, audioSettings: nil)
            let aac = AVAssetWriterInput(mediaType: .audio, outputSettings: [
                AVFormatIDKey: kAudioFormatMPEG4AAC, AVSampleRateKey: 44_100,
                AVNumberOfChannelsKey: 2, AVEncoderBitRateKey: rate.audio
            ])
            tracks.append((sound, aac, false))
        }
        for track in tracks {
            guard reader.canAdd(track.output), writer.canAdd(track.input) else { throw compressionError }
            reader.add(track.output)
            writer.add(track.input)
        }
        defer {
            if reader.status == .reading { reader.cancelReading() }
            if writer.status == .writing { writer.cancelWriting() }
        }
        guard reader.startReading() else { throw reader.error ?? compressionError }
        guard writer.startWriting() else { throw writer.error ?? compressionError }
        writer.startSession(atSourceTime: .zero)
        var lastProgress = -0.01
        // Interleave ready inputs so neither waits for the other to drain.
        while !tracks.isEmpty {
            try Task.checkCancellation()
            guard writer.status == .writing else { throw writer.error ?? compressionError }
            guard reader.status != .failed else { throw reader.error ?? compressionError }
            var advanced = false
            for i in tracks.indices.reversed() where tracks[i].input.isReadyForMoreMediaData {
                advanced = true
                try autoreleasepool {
                    let track = tracks[i]
                    guard let sample = track.output.copyNextSampleBuffer() else {
                        guard track.hasSamples else { throw reader.error ?? compressionError }
                        track.input.markAsFinished()
                        tracks.remove(at: i)
                        return
                    }
                    guard track.input.append(sample) else { throw writer.error ?? compressionError }
                    tracks[i].hasSamples = true
                    if track.input === picture {
                        let fraction = min(0.99, sample.presentationTimeStamp.seconds / duration.seconds)
                        if fraction >= lastProgress + 0.01 {
                            lastProgress = fraction
                            progress(fraction)
                        }
                    }
                }
            }
            if !advanced { try await Task.sleep(for: .milliseconds(5)) }
        }
        try Task.checkCancellation()
        guard reader.status == .completed else { throw reader.error ?? compressionError }
        writer.endSession(atSourceTime: duration)
        await writer.finishWriting()
        try Task.checkCancellation()
        guard writer.status == .completed else { throw writer.error ?? compressionError }
    }
}
