# Keep kotlinx.serialization serializers
-keepattributes *Annotation*, InnerClasses
-dontnote kotlinx.serialization.AnnotationsKt
-keepclassmembers class kotlinx.serialization.json.** {
    *** Companion;
}
-keepclasseswithmembers class kotlinx.serialization.json.** {
    kotlinx.serialization.KSerializer serializer(...);
}
-keep,includedescriptorclasses class dev.gpb.app.data.**$$serializer { *; }
-keepclassmembers class dev.gpb.app.data.** {
    *** Companion;
}
-keepclasseswithmembers class dev.gpb.app.data.** {
    kotlinx.serialization.KSerializer serializer(...);
}
