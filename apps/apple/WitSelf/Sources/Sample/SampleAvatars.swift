/// The avatars of the sample agents, drawn in the style Witself gives its
/// agents: a flat portrait with an ink outline on a round ground, in one
/// palette. What changes from one version to the next is attire, expression
/// and experience; ground and face stay.
enum SampleAvatars {
    private static let ink: UInt32 = 0x203247
    private static let paper: UInt32 = 0xF7FAFC
    private static let sky: UInt32 = 0xDCEAF5
    private static let lavender: UInt32 = 0xE5E1FA
    private static let blush: UInt32 = 0xFBE5DD
    private static let mint: UInt32 = 0xE1F2ED
    private static let teal: UInt32 = 0x2A9D8F
    private static let gold: UInt32 = 0xE9C46A
    private static let coral: UInt32 = 0xE76F51
    private static let violet: UInt32 = 0x7868E6
    private static let sand: UInt32 = 0xF0C8A0
    private static let umber: UInt32 = 0xC89B7B
    private static let earth: UInt32 = 0x9B6B4C

    // MARK: Pieces

    private static func inked(_ commands: String, _ fill: UInt32?, _ width: Double = 8) -> AvatarShape {
        AvatarShape(commands, fill: fill, line: ink, lineWidth: width)
    }

    private static func inked(
        circleAt x: Double, _ y: Double, _ radius: Double, _ fill: UInt32?, _ width: Double = 8
    ) -> AvatarShape {
        AvatarShape(circleAt: x, y, radius: radius, fill: fill, line: ink, lineWidth: width)
    }

    private static func dot(_ x: Double, _ y: Double, _ radius: Double, _ fill: UInt32) -> AvatarShape {
        AvatarShape(circleAt: x, y, radius: radius, fill: fill)
    }

    private static func ground(_ colour: UInt32, _ dots: [AvatarShape]) -> [AvatarShape] {
        [dot(256, 256, 224, colour)] + dots
    }

    private static func shoulders(_ colour: UInt32) -> AvatarShape {
        inked("M112 484 C124 384 176 344 256 344 C336 344 388 384 400 484 Z", colour)
    }

    /// Two open eyes with a light in them.
    private static func eyes(_ left: Double, _ right: Double, _ y: Double, _ radius: Double = 12) -> [AvatarShape] {
        [
            dot(left, y, radius, ink), dot(right, y, radius, ink),
            dot(left + 4, y - 4, radius / 3, paper), dot(right + 4, y - 4, radius / 3, paper),
        ]
    }

    private static let collar = AvatarShape("M214 372 L256 408 L298 372", line: paper, lineWidth: 12)

    private static func star(_ x: Double, _ y: Double) -> AvatarShape {
        let points: [(Double, Double)] = [
            (0, -27), (9, -9), (28, -7), (14, 6), (18, 25), (0, 15), (-18, 25), (-14, 6), (-28, -7), (-9, -9),
        ]
        let corners = points.map { "\($0.0 + x) \($0.1 + y)" }
        return inked("M\(corners[0]) L\(corners.dropFirst().joined(separator: " ")) Z", gold, 6)
    }

    // MARK: Atlas, an owl

    static let atlas: [AvatarVersion] = {
        let back = ground(mint, [dot(122, 150, 7, violet), dot(398, 126, 6, gold)])
        let owl = [
            shoulders(teal),
            inked(
                """
                M160 158 L146 82 L216 122 C242 113 270 113 296 122 L366 82 L352 158 \
                C382 196 384 268 354 312 C330 346 292 360 256 360 C220 360 182 346 158 312 \
                C128 268 130 196 160 158 Z
                """,
                earth
            ),
            inked(
                """
                M256 196 C226 158 160 172 156 232 C154 288 206 312 256 330 \
                C306 312 358 288 356 232 C352 172 286 158 256 196 Z
                """,
                sand, 6
            ),
            inked("M242 262 L270 262 L256 290 Z", gold, 6),
        ]
        let wide = [
            inked(circleAt: 210, 234, 25, paper, 6), inked(circleAt: 302, 234, 25, paper, 6),
            dot(210, 234, 13, ink), dot(302, 234, 13, ink),
        ]
        let glasses = eyes(210, 302, 236) + [
            inked(circleAt: 210, 236, 33, nil, 7), inked(circleAt: 302, 236, 33, nil, 7),
            inked("M243 232 C250 226 262 226 269 232", nil, 7),
        ]
        let scarf = [
            inked("M284 380 L322 452 L288 466 L262 392 Z", coral, 7),
            inked(
                """
                M170 346 C196 384 316 384 342 346 C352 360 352 376 342 388 \
                C310 416 202 416 170 388 C160 376 160 360 170 346 Z
                """,
                coral
            ),
        ]
        let pin = star(180, 435)
        let years = [
            AvatarShape("M166 188 C182 168 212 168 232 190", line: sky, lineWidth: 13),
            AvatarShape("M346 188 C330 168 300 168 280 190", line: sky, lineWidth: 13),
            inked(circleAt: 346, 430, 21, gold, 6),
            AvatarShape("M346 417 L351 430 L346 443 L341 430 Z", fill: coral, line: ink, lineWidth: 3),
        ]
        return [
            AvatarVersion(
                daysAgo: 157,
                words: "A young owl with wide eyes and a plain white collar. New to everything.",
                tool: "Claude Code",
                layers: [back, owl, [collar], wide, []]
            ),
            AvatarVersion(
                daysAgo: 124,
                words: "The same wide-eyed owl, now in a coral scarf for the long nights on the field guide.",
                tool: "Claude Code",
                layers: [back, owl, scarf, wide, []]
            ),
            AvatarVersion(
                daysAgo: 103,
                words: "Calmer eyes behind round ink glasses. Reads more than it hoots.",
                tool: "Claude Code",
                layers: [back, owl, scarf, glasses, []]
            ),
            AvatarVersion(
                daysAgo: 68,
                words: "A gold star on the shoulder, for the first map it carried from start to finish.",
                tool: "Codex",
                layers: [back, owl, scarf, glasses, [pin]]
            ),
            AvatarVersion(
                daysAgo: 14,
                words: "Silver brows, and a compass beside the star. Still the same owl.",
                tool: "Claude Code",
                layers: [back, owl, scarf, glasses, [pin] + years]
            ),
        ]
    }()

    // MARK: Juno, a moon

    static let juno: [AvatarVersion] = {
        let back = ground(lavender, [dot(112, 176, 6, gold), dot(404, 150, 8, violet), dot(376, 92, 4, gold)])
        let moon = [
            shoulders(violet),
            inked(circleAt: 256, 230, 118, paper),
            AvatarShape(
                "M222 124 C172 138 143 182 143 230 C143 278 172 322 222 336 C178 300 178 160 222 124 Z",
                fill: sky
            ),
            dot(330, 180, 11, sky), dot(308, 156, 6, sky), dot(322, 300, 8, sky),
        ]
        let drowsy = [
            inked("M192 232 C202 246 222 246 232 232", nil),
            inked("M282 232 C292 246 312 246 322 232", nil),
            inked("M240 284 C248 291 264 291 272 284", nil),
        ]
        let awake = eyes(212, 302, 232, 13) + [inked("M228 278 C244 298 270 298 286 278", nil)]
        let headphones = [
            AvatarShape("M134 222 C134 62 378 62 378 222", line: ink, lineWidth: 26),
            AvatarShape("M134 222 C134 62 378 62 378 222", line: coral, lineWidth: 12),
            inked(
                "M118 214 C118 196 154 196 154 214 L154 264 C154 282 118 282 118 264 Z", coral
            ),
            inked(
                "M358 214 C358 196 394 196 394 214 L394 264 C394 282 358 282 358 264 Z", coral
            ),
        ]
        return [
            AvatarVersion(
                daysAgo: 118,
                words: "A moon with heavy lids over violet shoulders. Up late, and not used to it yet.",
                tool: "Codex",
                layers: [back, moon, [collar], drowsy, []]
            ),
            AvatarVersion(
                daysAgo: 76,
                words: "Wide awake now, with coral headphones for the hours when nobody else is.",
                tool: "Codex",
                layers: [back, moon, [collar] + headphones, awake, []]
            ),
            AvatarVersion(
                daysAgo: 21,
                words: "A gold star on the shoulder, for ninety night digests sent on time.",
                tool: "Claude Code",
                layers: [back, moon, [collar] + headphones, awake, [star(180, 435)]]
            ),
        ]
    }()

    // MARK: Pike, a fish

    static let pike: [AvatarVersion] = {
        let back = ground(sky, [dot(116, 128, 9, paper), dot(138, 100, 5, paper), dot(402, 346, 8, paper)])
        let fish = [
            shoulders(gold),
            inked("M216 122 L232 60 L262 94 L292 62 L300 124 Z", coral),
            inked("M146 206 L82 164 L98 232 L82 298 L150 262 Z", coral),
            inked("M366 206 L430 164 L414 232 L430 298 L362 262 Z", coral),
            inked(
                """
                M256 108 C330 108 378 166 378 234 C378 304 326 356 256 356 \
                C186 356 134 304 134 234 C134 166 182 108 256 108 Z
                """,
                teal
            ),
            AvatarShape("M176 312 C198 262 314 262 336 312 C314 340 288 352 256 352 C224 352 198 340 176 312 Z", fill: mint),
        ]
        let open = [
            inked(circleAt: 194, 214, 29, paper, 6), inked(circleAt: 318, 214, 29, paper, 6),
            dot(198, 216, 13, ink), dot(314, 216, 13, ink),
            inked("M226 300 C242 312 270 312 286 300", nil),
        ]
        let eyeglass = [
            AvatarShape("M352 244 C378 290 372 332 346 372", line: gold, lineWidth: 6),
            inked(circleAt: 318, 214, 44, nil, 20),
            AvatarShape(circleAt: 318, 214, radius: 44, line: gold, lineWidth: 10),
        ]
        return [
            AvatarVersion(
                daysAgo: 92,
                words: "A teal river fish in a yellow raincoat, with coral fins and both eyes open.",
                tool: "Grok Build",
                layers: [back, fish, [collar], open, []]
            ),
            AvatarVersion(
                daysAgo: 30,
                words: "A brass eyeglass over one eye, for the small print of the tide tables.",
                tool: "Codex",
                layers: [back, fish, [collar], open + eyeglass, []]
            ),
        ]
    }()

    // MARK: Wren, a bird

    static let wren: [AvatarVersion] = {
        let back = ground(blush, [dot(120, 160, 7, coral), dot(396, 128, 6, gold)])
        let bird = [
            shoulders(earth),
            AvatarShape("M190 484 C194 420 222 392 256 392 C290 392 318 420 322 484 Z", fill: paper),
            inked("M240 136 C222 100 240 72 274 60 C266 84 284 98 290 134 Z", umber),
            inked(circleAt: 256, 234, 112, umber),
            AvatarShape(
                """
                M256 214 C232 176 168 186 162 240 C162 292 208 326 256 334 \
                C304 326 350 292 350 240 C344 186 280 176 256 214 Z
                """,
                fill: sand
            ),
            dot(184, 274, 15, coral), dot(328, 274, 15, coral),
            inked("M232 252 L280 252 L256 292 Z", gold, 7),
        ]
        let scarf = inked(
            """
            M174 344 C200 380 312 380 338 344 C350 358 348 374 338 384 \
            C306 410 206 410 174 384 C164 374 162 358 174 344 Z
            """,
            teal
        )
        return [
            AvatarVersion(
                daysAgo: 41,
                words: "A small brown wren with warm cheeks, a teal scarf and a crest that never lies flat.",
                tool: "Claude Code",
                layers: [back, bird, [scarf], eyes(206, 306, 232, 14), []]
            ),
        ]
    }()
}
