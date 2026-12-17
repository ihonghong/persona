// The module guard (docs/android/android.md "Modules"), applied to :app: `./gradlew :app:moduleGuard`. It reads every
// project of the build, not only the app's.
import persona.buildlogic.ModuleGuardTask

// Keep the compiler off the plugin classpath. Only the isolated guard worker needs the lexer.
val guardLexer = configurations.detachedConfiguration(
    dependencies.create("org.jetbrains.kotlin:kotlin-compiler-embeddable:$embeddedKotlinVersion"),
)

tasks.register<ModuleGuardTask>("moduleGuard") {
    group = "verification"
    description = "Checks project dependencies and production references to shell hosts."
    // Every project is configured before the task graph is built; only strings reach the task (configuration cache).
    val graph = rootProject.subprojects.flatMap { project ->
        project.configurations.flatMap { configuration ->
            configuration.dependencies.withType(ProjectDependency::class.java).map { "${project.path} -> ${it.path}" }
        }
    }.distinct().sorted()
    edges.set(graph)
    root.set(rootProject.layout.projectDirectory)
    lexer.from(guardLexer)
    sources.from(rootProject.fileTree(".") {
        include("app/src/**/*.kt", "app/src/**/*.java")
        for (group in listOf("module", "feature")) {
            include("$group/*/src/**/*.kt", "$group/*/src/**/*.java")
            exclude("$group/*/src/test*/**", "$group/*/src/androidTest*/**")
        }
    })
    baseline.set(rootProject.layout.projectDirectory.file("module-guard-baseline.txt"))
    report.set(layout.buildDirectory.file("reports/module-guard.txt"))
}
