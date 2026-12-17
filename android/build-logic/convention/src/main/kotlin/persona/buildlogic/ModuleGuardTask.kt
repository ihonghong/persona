package persona.buildlogic

import org.gradle.api.DefaultTask
import org.gradle.api.GradleException
import org.gradle.api.file.ConfigurableFileCollection
import org.gradle.api.file.DirectoryProperty
import org.gradle.api.file.RegularFileProperty
import org.gradle.api.provider.ListProperty
import org.gradle.api.logging.Logging
import org.gradle.api.tasks.Classpath
import org.gradle.api.tasks.Input
import org.gradle.api.tasks.InputFile
import org.gradle.api.tasks.InputFiles
import org.gradle.api.tasks.Internal
import org.gradle.api.tasks.OutputFile
import org.gradle.api.tasks.PathSensitive
import org.gradle.api.tasks.PathSensitivity
import org.gradle.api.tasks.TaskAction
import org.gradle.workers.WorkAction
import org.gradle.workers.WorkParameters
import org.gradle.workers.WorkerExecutor
import javax.inject.Inject

/** Runs [ModuleGuard] on the project dependencies [edges] (`from -> to`) and source references. */
abstract class ModuleGuardTask @Inject constructor(private val workers: WorkerExecutor) : DefaultTask() {
    @get:Classpath abstract val lexer: ConfigurableFileCollection
    @get:Input abstract val edges: ListProperty<String>
    @get:InputFiles @get:PathSensitive(PathSensitivity.RELATIVE) abstract val sources: ConfigurableFileCollection
    @get:Internal abstract val root: DirectoryProperty
    @get:InputFile @get:PathSensitive(PathSensitivity.RELATIVE) abstract val baseline: RegularFileProperty
    @get:OutputFile abstract val report: RegularFileProperty

    @TaskAction
    fun check() {
        workers.classLoaderIsolation { classpath.from(lexer) }.submit(ModuleGuardWork::class.java) {
            edges.set(this@ModuleGuardTask.edges)
            sources.from(this@ModuleGuardTask.sources)
            root.set(this@ModuleGuardTask.root)
            baseline.set(this@ModuleGuardTask.baseline)
            report.set(this@ModuleGuardTask.report)
        }
    }
}

abstract class ModuleGuardWork : WorkAction<ModuleGuardWork.Inputs> {
    interface Inputs : WorkParameters {
        val edges: ListProperty<String>
        val sources: ConfigurableFileCollection
        val root: DirectoryProperty
        val baseline: RegularFileProperty
        val report: RegularFileProperty
    }

    override fun execute() = with(parameters) {
        val rootDir = root.get().asFile
        val app = mutableMapOf<String, String>()
        val shell = mutableMapOf<String, String>()
        for (file in sources.files) {
            val path = file.relativeTo(rootDir).invariantSeparatorsPath
            val project = path.substringBefore("/src/").replace('/', ':')
            val target = if (project == "app") app else shell
            target[":$project/src/" + path.substringAfter("/src/")] = file.readText()
        }
        val pairs = edges.get().map { it.substringBefore(" -> ") to it.substringAfter(" -> ") }
        val violations = ModuleGuard.violations(pairs, app, shell)
        val baselineFile = baseline.get().asFile
        val failures = ModuleGuard.check(violations, ModuleGuard.baseline(baselineFile.readText()))
        report.get().asFile.writeText(violations.joinToString("\n", postfix = "\n"))
        if (failures.isNotEmpty()) throw GradleException(
            "Module guard (docs/android/android.md \"Modules\"; baseline ${baselineFile.relativeTo(rootDir)} only shrinks):\n" +
                failures.joinToString("\n") { "  $it" })
        Logging.getLogger(ModuleGuardWork::class.java).lifecycle("Module guard: PASSED (${edges.get().size} project dependencies, ${violations.size} in the baseline)")
    }
}
