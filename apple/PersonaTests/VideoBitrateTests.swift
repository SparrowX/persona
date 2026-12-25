import Foundation
import Testing
@testable import Persona

struct VideoBitrateTests {
    private let limit: Int64 = 200 << 20

    @Test func budgetsTheWholeClipIncludingSound() throws {
        let spoken = try #require(VideoBitrate(seconds: 1800, limit: limit, hasAudio: true))
        let silent = try #require(VideoBitrate(seconds: 1800, limit: limit, hasAudio: false))
        #expect(spoken.audio == 128_000)
        #expect(silent.audio == 0)
        #expect(spoken.video + spoken.audio == silent.video)
        #expect(Double(silent.video) * 1800 / 8 <= Double(limit) * 0.9)
        let longer = try #require(VideoBitrate(seconds: 3600, limit: limit, hasAudio: true))
        #expect(longer.audio == 64_000)
        #expect(longer.video < spoken.video)
        #expect(longer.video > 300_000)
    }

    @Test func dimensionsFollowRateAndSource() throws {
        let short = try #require(VideoBitrate(seconds: 60, limit: limit, hasAudio: true))
        let long = try #require(VideoBitrate(seconds: 3600, limit: limit, hasAudio: true))
        let portrait = CGSize(width: 1080, height: 1920)
        #expect(short.dimensions(for: portrait, fps: 30) == portrait)
        let small = try #require(long.dimensions(for: portrait, fps: 30))
        #expect(small.width < 540)
        #expect(abs(small.width / small.height - 9.0 / 16) < 0.01)
        #expect(Int(small.width).isMultiple(of: 2))
        #expect(Int(small.height).isMultiple(of: 2))
        #expect(short.dimensions(for: CGSize(width: 321, height: 241), fps: 0) == CGSize(width: 320, height: 240))
        #expect(long.dimensions(for: .zero, fps: 30) == nil)
    }

    @Test func impossibleBudgetsAreRejected() {
        for seconds in [0, -1, Double.nan, .infinity, 24 * 3600] {
            #expect(VideoBitrate(seconds: seconds, limit: limit, hasAudio: true) == nil)
        }
        #expect(VideoBitrate(seconds: 1, limit: 64, hasAudio: false) == nil)
    }
}
