plugins {
    id("com.android.application")
}

android {
    namespace = "org.example.yana.probe"
    compileSdk = 37

    defaultConfig {
        applicationId = "org.example.yana.probe"
        minSdk = 31
        targetSdk = 37
        versionCode = 2
        versionName = "0.0.2-phase1"
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    buildTypes {
        release {
            isMinifyEnabled = false
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}

dependencies {
    implementation("com.squareup.okhttp3:okhttp:5.5.1")
    testImplementation("junit:junit:4.13.2")
    androidTestImplementation("androidx.test:runner:1.7.0")
    androidTestImplementation("junit:junit:4.13.2")
}
