pluginManagement {
    plugins {
        id("com.android.application") version "8.11.1"
        id("com.android.library") version "8.11.1"
        kotlin("android") version "2.2.21"
        kotlin("plugin.serialization") version "2.2.21"
        id("org.jetbrains.kotlin.plugin.compose") version "2.2.21"
    }
    val local = java.util.Properties()
    settingsDir.resolve("pebble-local.properties").takeIf { it.isFile }?.inputStream()?.use { local.load(it) }
    val mirror = providers.gradleProperty("pebbleGoogleMaven").orNull ?: local.getProperty("pebbleGoogleMaven", "")
    settings.extra["pebbleGoogleMaven"] = mirror
    repositories {
        if (mirror.isNotBlank()) maven(mirror) {
            content { includeGroupByRegex("com\\.android.*"); includeGroupByRegex("androidx\\..*"); includeGroupByRegex("com\\.google.*") }
        } else google()
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        val mirror = settings.extra["pebbleGoogleMaven"] as String
        if (mirror.isNotBlank()) maven(mirror) {
            content { includeGroupByRegex("com\\.android.*"); includeGroupByRegex("androidx\\..*"); includeGroupByRegex("com\\.google.*") }
        } else google()
        mavenCentral()
    }
}

rootProject.name = "dome"
include(":sdk")
project(":sdk").projectDir = file("../../sdk/android/library")
