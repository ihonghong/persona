plugins {
    `kotlin-dsl`
}

kotlin {
    jvmToolchain(libs.versions.jdk.get().toInt())
}

// The lexer belongs only to the guard. Keep it off the classpath that applies precompiled plugins.
val guardLexer = "org.jetbrains.kotlin:kotlin-compiler-embeddable:$embeddedKotlinVersion"
tasks.named<org.jetbrains.kotlin.gradle.tasks.KotlinCompile>("compileKotlin") {
    libraries.from(configurations.detachedConfiguration(dependencies.create(guardLexer)))
}

dependencies {
    testImplementation(guardLexer)
    implementation(libs.android.gradlePlugin)
    implementation(libs.kotlin.gradlePlugin)
    implementation(libs.kotlin.composePlugin)
    implementation(libs.kotlin.serializationPlugin)
    implementation(libs.hilt.gradlePlugin)
    implementation(libs.ksp.gradlePlugin)
}

// ModuleGuard's own tests (scripts/ci/android.sh runs them with ./gradlew -p build-logic :convention:test).
dependencies {
    testImplementation(libs.junit)
}
