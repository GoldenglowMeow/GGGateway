import Foundation
import XCTest
@testable import GGGateway

final class FrameBoundaryTests: XCTestCase {
    func testMalformedTailKeepsPreviouslyDecodedContentAtEveryBoundary() throws {
        for raw in [
            #"[[[[[[[[null,"first"]],"model"]]]],[broken]],[0]]"#,
            #"[[[[[[[[null,"first"]],"model"],1]]]],["corrupt"]]"#
        ] {
            let bytes = Data(raw.utf8)
            for cut in 0...bytes.count {
                let decoder = WireStreamDecoder()
                var delivered: [String] = []
                do {
                    for segment in [bytes.prefix(cut), bytes.dropFirst(cut)] {
                        let chunks = try decoder.feed(Data(segment))
                        delivered += chunks.flatMap(\.parts).compactMap(\.text)
                        if let failure = decoder.takePendingFailure() { throw failure }
                    }
                    try decoder.finish()
                    XCTFail("Missing failure at \(cut)")
                } catch WireStreamDecoder.DecodeError.malformedStream {
                    XCTAssertEqual(delivered, ["first"], "split at \(cut)")
                }
            }
        }
    }
}
