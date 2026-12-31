/// The plan of the sample account. The limits are the Professional plan's.
struct SamplePlan: Equatable, Sendable {
    let name: String
    /// How many agents the account may have.
    let agentLimit: Int
    /// How much each agent may store.
    let memoryLimit: Int
    let factLimit: Int
    let secretLimit: Int
    /// The day of the month the plan renews on.
    let renewalDay: Int

    static let professional = SamplePlan(
        name: "Professional",
        agentLimit: 100,
        memoryLimit: 10_000,
        factLimit: 10_000,
        secretLimit: 100,
        renewalDay: 14
    )

    private static let months = [
        "January", "February", "March", "April", "May", "June",
        "July", "August", "September", "October", "November", "December",
    ]

    /// The month and day of the next renewal after `today`, as in
    /// "January 14". The month is cut to three letters with `short`.
    func renewal(after today: CalendarDay, short: Bool) -> String {
        let month = today.day < renewalDay ? today.month : today.month % 12 + 1
        let name = Self.months[month - 1]
        return "\(short ? String(name.prefix(3)) : name) \(renewalDay)"
    }
}
