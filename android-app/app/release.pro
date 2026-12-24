# Keep class names inspectable and fail the build if any experimental implementation survives R8.
-dontobfuscate
-checkdiscard class io.github.mrahmadt.handsetbridge.whatsapp.**
