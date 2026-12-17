import Foundation

/// The task and module routes one Hub connection (or one Manager entry of its roster) advertises (#34278).
nonisolated struct TaskRouteFeatures: Equatable, Sendable {
    var writeRoutes = false
    var personalTodos = false
    var taskWorkspace = false

    init() {}

    init(_ listed: Set<String>) {
        writeRoutes = listed.contains(TaskRouteCapabilities.writeRoutesFeature)
        personalTodos = listed.contains(TaskRouteCapabilities.personalTodosFeature)
        taskWorkspace = listed.contains(TaskRouteCapabilities.taskWorkspaceFeature)
    }
}

/// Capabilities a Hub advertises in its authenticated hello that decide the `/api/v1/tasks…` and module routes an
/// Apple client uses (#34278).
nonisolated enum TaskRouteCapabilities {
    static let writeRoutesFeature = "tasks_write_routes_v1"
    static let personalTodosFeature = "module.personal-todos"
    static let taskWorkspaceFeature = "module.task-workspace"

    private static let rememberedKeys: Set<String> = [writeRoutesFeature, personalTodosFeature, taskWorkspaceFeature]

    /// Keeps what `group`'s hub last listed for these features, for clients that read no hello (Intents and
    /// notification actions). A hello without features says nothing and keeps the remembered answer.
    static func remember(hello listed: Set<String>, group: String, in defaults: UserDefaults = .standard) {
        guard !listed.isEmpty else { return }
        defaults.set(listed.intersection(rememberedKeys).sorted(), forKey: key(group))
    }

    static func remembered(_ group: String, in defaults: UserDefaults = .standard) -> Set<String> {
        Set(defaults.stringArray(forKey: key(group)) ?? [])
    }

    /// The hub hello's aggregate features (its default target before a manager roster is read, or an older hub's only
    /// answer).
    static func apply(_ listed: Set<String>, to api: inout APIClient) {
        api.helloTaskRouteFeatures = TaskRouteFeatures(listed)
    }

    /// The capabilities of each Manager in the roster (`GET /api/v1/managers`) and the roster's default Manager; an
    /// explicit target is gated by its own entry instead of the hub hello aggregate.
    static func apply(managers: [String: TaskRouteFeatures], defaultManager: String?, to api: inout APIClient) {
        api.managerTaskRouteFeatures = managers
        api.taskRouteDefaultManager = defaultManager
    }

    private static func key(_ group: String) -> String { "hubTaskRouteFeatures." + group }
}

/// Choosing between the canonical `/api/v1/tasks…` / module route and the legacy `/api/v1/todos…` route (#34278).
///
/// A **write** chooses its prefix before sending, from the Hub's advertised capability. It is never replayed under the
/// other path after a failure (docs/protocol/rolling-upgrade-compatibility.md, "Negotiation rules"): a handler can
/// answer 404/405 for an unknown task or a refused action, and repeating a side-effecting request could apply it
/// twice.
///
/// A **read** may try the canonical route when advertised and fall back to the legacy route only when the Hub answers
/// that the route or Task Kernel contract is missing; it has no side effect.
nonisolated enum TaskRouteFallback {
    static let contractsUnavailable = "tasks_contracts_unavailable"

    /// Business 404s from a task or ask action: the handler ran, so the legacy route must not be tried.
    private static let businessNotFound: Set<String> = [
        "task_not_found", "todo_not_found", "ask_not_found", "machine_not_found",
    ]

    nonisolated static func isUnavailable(_ error: Error) -> Bool {
        guard let api = error as? APIError else { return false }
        if api.status == 501 { return true }
        if api.status == 409 { return api.code == contractsUnavailable }
        if api.status == 405 { return true }
        guard api.status == 404 else { return false }
        return !businessNotFound.contains(api.code ?? "")
    }

    /// A side-effecting request: pick the path before sending and never retry it under the other path.
    nonisolated static func write<Value>(canonical: Bool, _ task: () async throws -> Value,
                                         legacy: () async throws -> Value) async throws -> Value {
        try await (canonical ? task() : legacy())
    }

    /// A read-only request: use the canonical route when advertised, with a fallback when it is missing.
    nonisolated static func read<Value>(canonical: Bool, _ task: () async throws -> Value,
                                        legacy: () async throws -> Value) async throws -> Value {
        guard canonical else { return try await legacy() }
        do {
            return try await task()
        } catch let error where isUnavailable(error) {
            return try await legacy()
        }
    }
}
