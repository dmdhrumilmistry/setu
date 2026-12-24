// Versions are pinned exactly; see app/build.gradle.kts for the libraries.
plugins {
    id("com.android.application") version "9.5.3" apply false
    // Not applied anywhere: the Android plugin compiles Kotlin itself, and
    // this makes it do so with this version instead of the one it brings.
    id("org.jetbrains.kotlin.android") version "2.5.0" apply false
    id("org.jetbrains.kotlin.plugin.compose") version "2.5.0" apply false
    id("org.jetbrains.kotlin.plugin.serialization") version "2.5.0" apply false
}
