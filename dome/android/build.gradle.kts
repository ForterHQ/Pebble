plugins {
    id("com.android.application")
    kotlin("android")
    id("org.jetbrains.kotlin.plugin.compose")
}
val withDayProducts = providers.gradleProperty("withDaySubscriptionProducts").orElse("").get()
val productionUrl = providers.gradleProperty("pebbleServerURL").orElse("").get()
android {
    namespace = "com.pebble.demo"
    compileSdk = 36
    defaultConfig {
        applicationId = "com.pebble.demo"
        minSdk = 26
        targetSdk = 36
        ndk { abiFilters += listOf("arm64-v8a", "x86_64") }
        versionCode = 1
        versionName = "1.0"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        buildConfigField("String", "WITHDAY_SUBSCRIPTION_PRODUCTS", 34.toChar().toString() + withDayProducts.filter { it.isLetterOrDigit() || it in "_,.-" } + 34.toChar())
        buildConfigField("String", "SERVER_URL", "\"" + productionUrl.replace("\\", "\\\\").replace("\"", "\\\"") + "\"")
    }
    buildFeatures { compose = true; buildConfig = true }
}
kotlin { jvmToolchain(17) }
dependencies {
    implementation(project(":sdk"))
    implementation("com.android.billingclient:billing:8.0.0")
    implementation("com.journeyapps:zxing-android-embedded:4.3.0")
    implementation(platform("androidx.compose:compose-bom:2025.06.01"))
    implementation("androidx.activity:activity-compose:1.10.1")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.9.1")
    implementation("androidx.compose.foundation:foundation")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.material:material-icons-extended")
    implementation("androidx.compose.ui:ui-tooling-preview")
    debugImplementation("androidx.compose.ui:ui-tooling")
    testImplementation("junit:junit:4.13.2")
    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
}
