/// The small seeded generator of the concept (mulberry32), ported bit for bit
/// so that a seed draws the same sample day here as in the drawing.
struct SampleRandom: Sendable {
    private var state: UInt32

    init(seed: UInt32) {
        state = seed
    }

    /// The next value in 0 ..< 1.
    mutating func next() -> Double {
        state &+= 0x6D2B_79F5
        var t = (state ^ (state >> 15)) &* (1 | state)
        t = (t &+ ((t ^ (t >> 7)) &* (61 | t))) ^ t
        return Double(t ^ (t >> 14)) / 4_294_967_296
    }
}
