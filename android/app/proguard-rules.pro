# The Go core calls into these classes through JNI, by name: keep them whole.
-keep class go.** { *; }
-keep class setukit.** { *; }
# Kotlin classes that implement the core's interfaces are reached the same way.
-keep class * implements setukit.Listener { *; }
-keep class * implements setukit.Signer { *; }
# kotlinx.serialization
-keepattributes *Annotation*, InnerClasses
-keepclassmembers @kotlinx.serialization.Serializable class ** {
    *** Companion;
    kotlinx.serialization.KSerializer serializer(...);
}
