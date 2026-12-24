import java.util.Properties

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.plugin.compose")
    id("com.google.devtools.ksp")
}

// Release signing comes from HB_RELEASE_* environment variables or from the
// gitignored android-app/release-signing.properties (storeFile, storePassword,
// keyAlias, keyPassword). Without either, the release APK is built unsigned.
val releaseSigning: Map<String, String>? = run {
    val file = rootProject.file("release-signing.properties")
    val props = Properties().apply { if (file.isFile) file.inputStream().use(::load) }
    val values = mapOf(
        "storeFile" to (System.getenv("HB_RELEASE_STORE_FILE") ?: props.getProperty("storeFile")),
        "storePassword" to (System.getenv("HB_RELEASE_STORE_PASSWORD") ?: props.getProperty("storePassword")),
        "keyAlias" to (System.getenv("HB_RELEASE_KEY_ALIAS") ?: props.getProperty("keyAlias")),
        "keyPassword" to (System.getenv("HB_RELEASE_KEY_PASSWORD") ?: props.getProperty("keyPassword")),
    ).filterValues { !it.isNullOrBlank() }.mapValues { it.value!! }
    when {
        values.isEmpty() -> null
        values.size < 4 -> throw GradleException(
            "Incomplete release signing config; missing ${
                listOf("storeFile", "storePassword", "keyAlias", "keyPassword") - values.keys
            }",
        )
        else -> values
    }
}

// Debug builds trust a private development CA only when scripts/make-dev-tls.sh
// has written one; the certificate is gitignored, so fresh clones build without it.
val devCaCert = file("src/devCa/res/raw/handsetbridge_dev_ca.crt")

android {
    namespace = "io.github.mrahmadt.handsetbridge"
    compileSdk = 37

    defaultConfig {
        applicationId = "io.github.mrahmadt.handsetbridge"
        minSdk = 31
        targetSdk = 37
        versionCode = 3
        versionName = "1.0.0-rc.1"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }

    signingConfigs {
        if (releaseSigning != null) {
            create("release") {
                storeFile = rootProject.file(releaseSigning.getValue("storeFile"))
                storePassword = releaseSigning.getValue("storePassword")
                keyAlias = releaseSigning.getValue("keyAlias")
                keyPassword = releaseSigning.getValue("keyPassword")
            }
        }
    }

    buildTypes {
        getByName("debug") {
            buildConfigField("boolean", "EXPERIMENTAL_WHATSAPP", "true")
        }
        getByName("release") {
            buildConfigField("boolean", "EXPERIMENTAL_WHATSAPP", "false")
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "release.pro")
            if (releaseSigning != null) signingConfig = signingConfigs.getByName("release")
        }
    }

    sourceSets {
        getByName("debug") {
            if (devCaCert.isFile) {
                manifest.srcFile("src/devCa/AndroidManifest.xml")
                res.srcDir("src/devCa/res")
            }
        }
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    testOptions {
        unitTests.isReturnDefaultValues = true
    }
}

// Capture and line binding only exist in the debug app. Run their suite there.
tasks.withType<Test>().configureEach {
    if (name == "testReleaseUnitTest") exclude("**/whatsapp/WhatsAppCaptureTest*")
}

ksp {
    arg("room.schemaLocation", "$projectDir/schemas")
}

dependencies {
    implementation(platform("androidx.compose:compose-bom:2026.12.00"))
    implementation("androidx.activity:activity-compose:1.13.0")
    implementation("androidx.camera:camera-camera2:1.7.0")
    implementation("androidx.camera:camera-lifecycle:1.7.0")
    implementation("androidx.camera:camera-view:1.7.0")
    implementation("com.google.zxing:core:3.6.0")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.ui:ui-tooling-preview")
    implementation("androidx.lifecycle:lifecycle-viewmodel-compose:2.11.1")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.11.1")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.11.0")
    implementation("com.squareup.okhttp3:okhttp:5.5.1")
    implementation("androidx.room:room-runtime:2.8.5")
    implementation("androidx.room:room-ktx:2.8.5")
    ksp("androidx.room:room-compiler:2.8.5")
    debugImplementation("androidx.compose.ui:ui-tooling")

    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20250517")
    testImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-test:1.11.0")
    testImplementation("com.squareup.okhttp3:mockwebserver3:5.5.1")
    testImplementation("com.squareup.okhttp3:okhttp-tls:5.5.1")

    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("androidx.test.ext:junit:1.3.0")
    androidTestImplementation("junit:junit:4.13.2")
    androidTestImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.11.0")
}
