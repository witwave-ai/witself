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

    /// The month and day of the next renewal after `today`, as in
    /// "January 14". The month is cut to three letters with `short`.
    func renewal(after today: CalendarDay, short: Bool) -> String {
        let month = today.day < renewalDay ? today.month : today.month % 12 + 1
        return "\(CalendarDay.name(ofMonth: month, short: short)) \(renewalDay)"
    }
}
