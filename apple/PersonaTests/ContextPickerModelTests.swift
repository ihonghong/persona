import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Add as Context in the composer's + (#3721) against a FakeHub: each kind's list, narrowed to the words typed, and what a
/// pick carries to the model.
@MainActor
struct ContextPickerModelTests {
    private func deps(_ hub: FakeHub, personalTodos: Bool = true) -> AssistantDeps {
        if personalTodos { hub.taskRouteFeatures.insert(TaskRouteCapabilities.personalTodosFeature) }
        return AssistantDeps(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in })
    }

    @Test func toDosListOpenOnesFirstAndNarrowToTheWordsTyped() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos", json: #"""
            {"todos":[{"id":"t1","title":"续签护照","done_at":"2026-11-01T08:00:00Z","agents":[]},
                      {"id":"t2","title":"预订周五的餐厅","notes":"四个人，靠窗","agents":[]},
                      {"id":"t3","title":"整理发票","agents":[]}]}
            """#)
        let page = ContextPickerModel(kind: .todo, deps: deps(hub))
        await page.load(query: "")
        #expect(page.loaded && page.error == nil)
        #expect(page.rows.map(\.title).last == "续签护照", "a done to-do goes after the open ones")
        await page.load(query: "靠窗")
        #expect(page.rows.map(\.title) == ["预订周五的餐厅"], "the notes are searched too")
        #expect(hub.sent("GET", "/api/v1/todos").count == 1, "the list is read once and narrowed here")
    }

    /// The merged list keeps supervised Agent tasks (the `schedule_only` rows the personal-todos module list drops)
    /// beside personal to-dos, even when the Hub advertises the personal-todos module (#34278).
    @Test func agentTasksStayInTheListWhenThePersonalTodosModuleIsAdvertised() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos", json: #"""
            {"todos":[{"id":"p1","title":"交水电费","item_type":"todo","agents":[]},
                      {"id":"a1","title":"给发布流程加回归测试","item_type":"task",
                       "agents":[{"machine_id":"m1","session_id":"s1","state":"working"}]}]}
            """#)
        hub.on("GET", "/api/v1/modules/personal-todos/items", json: #"""
            {"items":[{"id":"p1","title":"交水电费"}]}
            """#)
        let page = ContextPickerModel(kind: .todo, deps: deps(hub))
        await page.load(query: "")
        #expect(page.rows.map(\.title).contains("交水电费"))
        #expect(page.rows.map(\.title).contains("给发布流程加回归测试"))
        #expect(hub.sent("GET", "/api/v1/todos").count == 1)
        #expect(hub.sent("GET", "/api/v1/modules/personal-todos/items").isEmpty,
                "the module list filters schedule_only Agent tasks out")
    }

    /// Without the advertised personal-todos capability the merged list is read directly.
    @Test func aToDoListWithoutTheCapabilityUsesTheLegacyRoute() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos", json: #"""
            {"todos":[{"id":"t2","title":"预订周五的餐厅","notes":"四个人，靠窗","agents":[]}]}
            """#)
        let page = ContextPickerModel(kind: .todo, deps: deps(hub, personalTodos: false))
        await page.load(query: "")
        #expect(page.rows.map(\.title) == ["预订周五的餐厅"])
        #expect(hub.sent("GET", "/api/v1/todos").count == 1)
        #expect(hub.sent("GET", "/api/v1/modules/personal-todos/items").isEmpty)
    }

    /// A multi-manager Hub reads the same merged legacy list.
    @Test func aToDoListOnAMultiManagerHubUsesTheMergedRoute() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos", json: #"""
            {"todos":[{"id":"t1","title":"甲的待办","manager":"home","agents":[]},
                      {"id":"t2","title":"乙的待办","manager":"work","agents":[]}]}
            """#)
        let page = ContextPickerModel(kind: .todo, deps: deps(hub))
        await page.load(query: "")
        #expect(page.rows.map(\.title) == ["甲的待办", "乙的待办"])
        #expect(hub.sent("GET", "/api/v1/todos").count == 1)
    }

    @Test func knowledgeSearchesTheHubOnceWordsAreTyped() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/kb-search") { req in
            #expect(req.query["q"] == "博客")
            #expect(req.query["results"] == "1")
            return Data(#"""
                {"results":[{"entry":{"kind":"projects","id":"blog","name":"博客迁移到 Astro","one_line":"迁移计划","relevance":3},"count":2}]}
                """#.utf8)
        }
        let page = ContextPickerModel(kind: .knowledge, deps: deps(hub))
        await page.load(query: "博客")
        #expect(page.rows.map(\.title) == ["博客迁移到 Astro"])
    }

    @Test func aListThatCannotBeReadSaysWhy() async {
        let hub = FakeHub() // no Inbox route: the hub answers 404
        let page = ContextPickerModel(kind: .inbox, deps: deps(hub))
        await page.load(query: "")
        #expect(page.loaded && page.rows.isEmpty)
        #expect(page.error != nil)
    }

    @Test func aToDoCarriesItsTitleNotesAndIdAndLeadsBackToIt() throws {
        let todo = try JSON.decoder.decode(TodoItem.self, from: Data(#"{"id":"t2","title":"预订周五的餐厅","notes":"四个人，靠窗","agents":[]}"#.utf8))
        let ref = ContextPickerModel.contextRef(todo)
        #expect(ref.kind == "context")
        #expect(ref.url == "persona://task/t2")
        #expect(ref.title == String(localized: "To-do · \("预订周五的餐厅")"))
        #expect(ref.text.contains("四个人，靠窗") && ref.text.contains("t2"))
        #expect(ref.quoteHeading == String(localized: "Quoting \(ref.label)"), "the to-do is quoted as a whole, not as selected text")
    }

    @Test func aNoteLeadsBackToItsEntry() {
        let entry = KBEntry(kind: "projects", id: "blog", name: "博客迁移到 Astro", oneLine: "迁移计划", relevance: 3)
        let ref = KnowledgeDetailView.contextRef(entry, detail: nil, link: true)
        #expect(ref.url == "persona://kb/projects/blog")
        #expect(ref.text == "迁移计划")
        #expect(KnowledgeDetailView.contextRef(entry, detail: nil).url.isEmpty, "Hand to AI's block stays as it was")
    }
}
