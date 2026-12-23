import java.security.MessageDigest

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.plugin.compose")
    id("org.jetbrains.kotlin.plugin.serialization")
}

// The release tag (v1.2.3) names the app's version; local builds are 0.0.0.
val setuVersion: String = (System.getenv("SETU_VERSION") ?: "v0.0.0").removePrefix("v")
val setuVersionCode: Int = setuVersion.substringBefore('-').split('.').mapNotNull { it.toIntOrNull() }
    .let { (it + listOf(0, 0, 0)).take(3) }
    .let { (maj, min, patch) -> 1 + maj * 1_000_000 + min * 1_000 + patch }

android {
    namespace = "io.github.dmdhrumilmistry.setu"
    // Compose 1.13 needs the 37.1 APIs; targetSdk decides how Android treats the app.
    compileSdk {
        version = release(37) { minorApiLevel = 1 }
    }

    defaultConfig {
        applicationId = "io.github.dmdhrumilmistry.setu"
        minSdk = 30
        targetSdk = 36
        versionCode = setuVersionCode
        versionName = setuVersion
    }

    // Release builds are signed only in CI, with the keystore from the
    // repository's secrets (see android/README.md). Without it a release
    // build stays unsigned.
    val keystore = System.getenv("SETU_ANDROID_KEYSTORE")
    if (keystore != null && file(keystore).exists()) {
        signingConfigs.create("release") {
            storeFile = file(keystore)
            storePassword = System.getenv("SETU_ANDROID_KEYSTORE_PASSWORD")
            keyAlias = System.getenv("SETU_ANDROID_KEY_ALIAS")
            keyPassword = System.getenv("SETU_ANDROID_KEY_PASSWORD")
            enableV1Signing = false
            enableV2Signing = true
            enableV3Signing = true
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            signingConfig = signingConfigs.findByName("release")
        }
        // What the emulator test runs: shrunk and optimized like a release,
        // where a missing keep rule shows, with the debug build's test hook
        // and signing. Never published.
        create("minified") {
            initWith(getByName("release"))
            signingConfig = signingConfigs.getByName("debug")
        }
    }

    sourceSets {
        getByName("minified") {
            // Not `java`: Kotlin files are compiled only from folders listed here.
            kotlin.directories += "src/debug/java"
            manifest.srcFile("src/debug/AndroidManifest.xml")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    packaging {
        resources.excludes += setOf("META-INF/{AL2.0,LGPL2.1}", "META-INF/*.version")
    }

    lint {
        // The Go core is a prebuilt AAR; lint the app's own code strictly.
        abortOnError = true
        warningsAsErrors = false
        // Lint runs in CI (lintDebug); a lint finding must not stop a release.
        checkReleaseBuilds = false
    }
}

kotlin {
    compilerOptions {
        jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
    }
}

/**
 * Copies the terminal (xterm.js and the Nerd Font symbols it falls back to
 * for shell prompts' icons) from web/vendor into the app's assets, after
 * checking each file against web/vendor/SHA256SUMS: the app ships exactly
 * the reviewed, pinned files the web client does, or does not build.
 */
abstract class VendorTerminalAssets : DefaultTask() {
    @get:InputDirectory
    abstract val vendor: DirectoryProperty

    @get:OutputDirectory
    abstract val outputDir: DirectoryProperty

    @TaskAction
    fun copy() {
        val dir = vendor.get().asFile
        val sums = dir.resolve("SHA256SUMS").readLines()
            .map { it.trim().split(Regex("\\s+")) }
            .filter { it.size == 2 }
            .associate { (sum, name) -> name.removePrefix("*") to sum }
        val out = outputDir.get().asFile.resolve("terminal/vendor")
        out.deleteRecursively()
        out.mkdirs()
        for (name in listOf("xterm.mjs", "xterm.css", "addon-fit.mjs", "SymbolsNerdFontMono-Regular.ttf")) {
            val bytes = dir.resolve(name).readBytes()
            val got = MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
            check(got == sums[name]) { "web/vendor/$name does not match web/vendor/SHA256SUMS" }
            out.resolve(name).writeBytes(bytes)
        }
    }
}

val vendorTerminalAssets = tasks.register<VendorTerminalAssets>("vendorTerminalAssets") {
    vendor.set(rootProject.layout.projectDirectory.dir("../web/vendor"))
}

/**
 * The remote desktop screen: the page shared with the iOS app
 * (mobile/desktop) and the web client's own viewer it runs (web/js:
 * desktop.mjs, keymap.mjs, audio.mjs, upload.mjs, and web/style.css), laid
 * out as the apps serve them: app/desktop/, app/js/, app/style.css. Taking
 * them from the web client, not a copy, keeps one desktop protocol.
 */
abstract class SharedDesktopAssets : DefaultTask() {
    @get:InputDirectory
    abstract val web: DirectoryProperty

    @get:InputDirectory
    abstract val page: DirectoryProperty

    @get:OutputDirectory
    abstract val outputDir: DirectoryProperty

    @TaskAction
    fun copy() {
        val out = outputDir.get().asFile.resolve("app")
        out.deleteRecursively()
        page.get().asFile.copyRecursively(out.resolve("desktop"))
        val js = web.get().asFile.resolve("js")
        for (name in listOf("desktop.mjs", "keymap.mjs", "audio.mjs", "upload.mjs")) {
            js.resolve(name).copyTo(out.resolve("js/$name"))
        }
        web.get().asFile.resolve("style.css").copyTo(out.resolve("style.css"))
    }
}

val sharedDesktopAssets = tasks.register<SharedDesktopAssets>("sharedDesktopAssets") {
    web.set(rootProject.layout.projectDirectory.dir("../web"))
    page.set(rootProject.layout.projectDirectory.dir("../mobile/desktop"))
}

androidComponents {
    onVariants { variant ->
        variant.sources.assets?.addGeneratedSourceDirectory(vendorTerminalAssets, VendorTerminalAssets::outputDir)
        variant.sources.assets?.addGeneratedSourceDirectory(sharedDesktopAssets, SharedDesktopAssets::outputDir)
    }
}

dependencies {
    // The Go core (mobile/setukit), built by scripts/build-core.sh.
    implementation(files("libs/setukit.aar"))

    implementation(platform("androidx.compose:compose-bom:2026.12.00"))
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.foundation:foundation")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.activity:activity-compose:1.12.1")
    implementation("androidx.core:core-ktx:1.20.0")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.10.0")
    implementation("androidx.lifecycle:lifecycle-process:2.10.0")
    implementation("androidx.webkit:webkit:1.15.0")
    implementation("androidx.biometric:biometric:1.4.0")
    implementation("androidx.fragment:fragment-ktx:1.9.2")
    implementation("androidx.camera:camera-camera2:1.5.2")
    implementation("androidx.camera:camera-lifecycle:1.5.2")
    implementation("androidx.camera:camera-view:1.5.2")
    implementation("com.google.zxing:core:3.6.0")
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.13.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.11.0")

    testImplementation("junit:junit:4.13.2")
}
