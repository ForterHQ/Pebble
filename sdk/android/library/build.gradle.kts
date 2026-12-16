import java.util.Properties

plugins {
    id("com.android.library")
    kotlin("android")
    kotlin("plugin.serialization")
    id("maven-publish")
}

val nativeFiles = layout.buildDirectory.dir("generated/pebble-sync")
val sdkRoot = projectDir.parentFile
val repoRoot = sdkRoot.parentFile.parentFile
val nativeScript = sdkRoot.resolve("build-native.sh")
val local = Properties().apply {
    rootProject.file("pebble-local.properties").takeIf { it.isFile }?.inputStream()?.use { load(it) }
}
val goSumDB = providers.gradleProperty("pebbleGoSumDB").orElse(local.getProperty("pebbleGoSumDB", ""))
val compilePebbleSync by tasks.registering(Exec::class) {
    inputs.files(fileTree(sdkRoot.resolve("native")) { include("*.go", "go.mod", "go.sum") })
    inputs.files(fileTree(repoRoot.resolve("server/sync")) { include("client/**/*.go", "protocol/**/*.go") })
    inputs.files(fileTree(repoRoot.resolve("server/auth/signature")) { include("**/*.go") })
    inputs.files(repoRoot.resolve("go.mod"), repoRoot.resolve("go.sum"), nativeScript)
    inputs.property("goSumDB", goSumDB)
    outputs.dir(nativeFiles)
    commandLine("bash", nativeScript, nativeFiles.get().asFile.absolutePath)
    val sdkDirectory = androidComponents.sdkComponents.sdkDirectory
    doFirst {
        environment("ANDROID_HOME", sdkDirectory.get().asFile.absolutePath)
        goSumDB.get().takeIf(String::isNotBlank)?.let { environment("GOSUMDB", it) }
    }
}

android {
    namespace = "com.pebble.sdk"
    compileSdk = 36
    defaultConfig {
        minSdk = 26
        consumerProguardFiles("consumer-rules.pro")
    }
    buildFeatures { buildConfig = true }
    sourceSets["main"].jniLibs.srcDir(nativeFiles.map { it.dir("jni") })
    publishing { singleVariant("release") { withSourcesJar() } }
}

kotlin { jvmToolchain(17) }

tasks.named("preBuild") { dependsOn(compilePebbleSync) }

dependencies {
    implementation(files(nativeFiles.map { it.file("pebble-sync.jar") }).builtBy(compilePebbleSync))
    api("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
    api("org.jetbrains.kotlinx:kotlinx-serialization-json:1.8.1")
    api("com.squareup.okhttp3:okhttp:4.12.0")
    testImplementation("junit:junit:4.13.2")
}

publishing {
    publications.register<MavenPublication>("release") {
        groupId = "com.pebble"
        artifactId = "sdk-android"
        version = "0.1.0"
        afterEvaluate { from(components["release"]) }
    }
}
