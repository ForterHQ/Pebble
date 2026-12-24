plugins {
    id("com.android.library")
    kotlin("android")
    kotlin("plugin.serialization")
    id("maven-publish")
}

val rustRoot = projectDir.resolve("../../rust").canonicalFile
val nativeFiles = layout.buildDirectory.dir("generated/pebble-rust")
val compilePebbleRust by tasks.registering(Exec::class) {
    inputs.files(fileTree(rustRoot) { include("*.toml", "*.lock", "*.sh", "core/**", "bindings/**", "demo/**") })
    outputs.dir(nativeFiles)
    commandLine("bash", rustRoot.resolve("build-native.sh"), "android", nativeFiles.get().asFile)
    val sdkDirectory = androidComponents.sdkComponents.sdkDirectory
    doFirst {
        environment("ANDROID_HOME", sdkDirectory.get().asFile)
    }
}

android {
    namespace = "com.pebble.sdk"
    compileSdk = 36
    defaultConfig {
        minSdk = 26
        consumerProguardFiles("consumer-rules.pro")
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    buildFeatures { buildConfig = true }
    sourceSets["main"].jniLibs.srcDir(nativeFiles.map { it.dir("jni") })
    publishing { singleVariant("release") { withSourcesJar() } }
}

kotlin {
    jvmToolchain(17)
    sourceSets["main"].kotlin.srcDir(nativeFiles.map { it.dir("kotlin") })
}

tasks.named("preBuild") { dependsOn(compilePebbleRust) }

dependencies {
    implementation("net.java.dev.jna:jna:5.17.0@aar")
    api("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
    api("org.jetbrains.kotlinx:kotlinx-serialization-json:1.8.1")
    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
}

publishing {
    publications.register<MavenPublication>("release") {
        groupId = "com.pebble"
        artifactId = "sdk-android"
        version = "0.1.0"
        afterEvaluate { from(components["release"]) }
    }
}
