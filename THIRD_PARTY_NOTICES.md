# Third-party notices

HandsetBridge's own code is licensed under the [Apache License 2.0](LICENSE).
The distributed binaries also contain the third-party components below, each
under its own license. Licenses are taken from the upstream Maven POMs, Go
module sources, npm package notices and the SQLCipher source tree. The MCP Apps
UI's bundled npm dependency notices are generated at build time and shipped in
the gateway image.

## Gateway container image

The image contains the license file of every bundled component under
`/usr/share/licenses/handsetbridge-gateway/`, collected automatically during
the build (`gateway/Dockerfile`).

| Component | Version | License |
|---|---|---|
| Go standard library and runtime | 1.27.5 | BSD-3-Clause |
| SQLCipher Community Edition | commit 367f8d6 (4.x) | BSD-3-Clause style (Zetetic LLC) |
| SQLite (inside SQLCipher) | bundled | Public domain |
| github.com/mattn/go-sqlite3 | 1.14.55 | MIT |
| github.com/modelcontextprotocol/go-sdk | 1.9.1 | Apache-2.0 and MIT (upstream transition terms) |
| MCP Apps UI (`@modelcontextprotocol/ext-apps` and bundled imports) | ext-apps 2.2.0; transitive versions in `gateway/mcp_app/package-lock.json` | See `/usr/share/licenses/handsetbridge-gateway/mcp-app/THIRD_PARTY_NOTICES.md` in the image |
| github.com/coder/websocket | 1.8.17 | ISC |
| github.com/pquerna/otp | 1.5.0 | Apache-2.0 |
| github.com/boombuler/barcode | 1.2.0 | MIT |
| github.com/google/jsonschema-go | 0.4.4 | MIT |
| github.com/segmentio/asm, github.com/segmentio/encoding | 1.1.3, 0.5.4 | MIT |
| github.com/yosida95/uritemplate/v3 | 3.0.2 | BSD-3-Clause |
| golang.org/x/crypto, oauth2, sync, sys, time | see `gateway/go.mod` | BSD-3-Clause (plus Google patent grant) |
| Debian bookworm-slim base packages (OpenSSL 3 `libssl3`, `ca-certificates`, `curl` and dependencies) | pinned base digest | Various; see `/usr/share/doc/*/copyright` in the image |

## Android app (APK)

The release APK's runtime classpath has 156 resolved libraries:
154 are Apache-2.0 and 2 carry other terms.

### Other licenses

| Component | Version | License |
|---|---|---|
| `androidx.camera:camera-core` | 1.7.0 | Apache-2.0 and BSD-3-Clause |
| `org.checkerframework:checker-qual` | 3.43.0 | MIT |

The Checker Framework qualifiers (`checker-qual`) carry this notice:

> Copyright 2004-present by the Checker Framework developers
>
> Permission is hereby granted, free of charge, to any person obtaining a copy
> of this software and associated documentation files (the "Software"), to deal
> in the Software without restriction, including without limitation the rights
> to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
> copies of the Software, and to permit persons to whom the Software is
> furnished to do so, subject to the following conditions:
>
> The above copyright notice and this permission notice shall be included in
> all copies or substantial portions of the Software.
>
> THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
> IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
> FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
> AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
> LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
> OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
> SOFTWARE.

AndroidX CameraX `camera-core` declares Apache-2.0 and BSD-3-Clause for its
bundled native image-processing code; see the
[AndroidX source](https://android.googlesource.com/platform/frameworks/support/+/refs/heads/androidx-main/camera/)
for the notices.

### Apache-2.0 libraries

The full text of the Apache License 2.0 is in [LICENSE](LICENSE).

- `androidx.activity`: activity 1.13.0, activity-compose 1.13.0, activity-ktx 1.13.0
- `androidx.annotation`: annotation 1.10.0, annotation-experimental 1.5.0, annotation-jvm 1.10.0
- `androidx.appcompat`: appcompat 1.1.0, appcompat-resources 1.1.0
- `androidx.arch.core`: core-common 2.2.0, core-runtime 2.2.0
- `androidx.autofill`: autofill 1.0.0
- `androidx.camera`: camera-camera2 1.7.0, camera-camera2-pipe 1.7.0, camera-common 1.7.0, camera-lifecycle 1.7.0, camera-video 1.7.0, camera-view 1.7.0
- `androidx.camera.featurecombinationquery`: featurecombinationquery 1.7.0
- `androidx.camera.viewfinder`: viewfinder-core 1.5.1
- `androidx.collection`: collection 1.6.0, collection-jvm 1.6.0, collection-ktx 1.6.0
- `androidx.compose.animation`: animation 1.13.1, animation-android 1.13.1, animation-core 1.13.1, animation-core-android 1.13.1
- `androidx.compose.foundation`: foundation 1.13.1, foundation-android 1.13.1, foundation-layout 1.13.1, foundation-layout-android 1.13.1
- `androidx.compose.material`: material-ripple 1.13.1, material-ripple-android 1.13.1
- `androidx.compose.material3`: material3 1.5.0, material3-android 1.5.0, material3-ripple 1.5.0, material3-ripple-android 1.5.0
- `androidx.compose.runtime`: runtime 1.13.1, runtime-android 1.13.1, runtime-annotation 1.13.1, runtime-annotation-android 1.13.1, runtime-retain 1.13.1, runtime-retain-android 1.13.1, runtime-saveable 1.13.1, runtime-saveable-android 1.13.1
- `androidx.compose.ui`: ui 1.13.1, ui-android 1.13.1, ui-geometry 1.13.1, ui-geometry-android 1.13.1, ui-graphics 1.13.1, ui-graphics-android 1.13.1, ui-text 1.13.1, ui-text-android 1.13.1, ui-tooling-preview 1.13.1, ui-tooling-preview-android 1.13.1, ui-unit 1.13.1, ui-unit-android 1.13.1, ui-util 1.13.1, ui-util-android 1.13.1
- `androidx.concurrent`: concurrent-futures 1.1.0, concurrent-futures-ktx 1.1.0
- `androidx.core`: core 1.19.0, core-backported-fixes 1.0.0, core-ktx 1.19.0, core-viewtree 1.0.0
- `androidx.cursoradapter`: cursoradapter 1.0.0
- `androidx.customview`: customview 1.0.0, customview-poolingcontainer 1.0.0
- `androidx.drawerlayout`: drawerlayout 1.0.0
- `androidx.emoji2`: emoji2 1.7.0
- `androidx.exifinterface`: exifinterface 1.4.2
- `androidx.fragment`: fragment 1.1.0
- `androidx.graphics`: graphics-path 1.1.0, graphics-shapes 1.0.1, graphics-shapes-android 1.0.1
- `androidx.interpolator`: interpolator 1.0.0
- `androidx.lifecycle`: lifecycle-common 2.11.1, lifecycle-common-java8 2.11.1, lifecycle-common-jvm 2.11.1, lifecycle-livedata 2.11.1, lifecycle-livedata-core 2.11.1, lifecycle-livedata-core-ktx 2.11.1, lifecycle-process 2.11.1, lifecycle-runtime 2.11.1, lifecycle-runtime-android 2.11.1, lifecycle-runtime-compose 2.11.1, lifecycle-runtime-compose-android 2.11.1, lifecycle-runtime-ktx 2.11.1, lifecycle-runtime-ktx-android 2.11.1, lifecycle-viewmodel 2.11.1, lifecycle-viewmodel-android 2.11.1, lifecycle-viewmodel-compose 2.11.1, lifecycle-viewmodel-compose-android 2.11.1, lifecycle-viewmodel-ktx 2.11.1, lifecycle-viewmodel-savedstate 2.11.1, lifecycle-viewmodel-savedstate-android 2.11.1
- `androidx.loader`: loader 1.0.0
- `androidx.media3`: media3-common 1.9.0, media3-container 1.9.0, media3-muxer 1.9.0
- `androidx.navigationevent`: navigationevent 1.1.0, navigationevent-android 1.1.0, navigationevent-compose 1.1.0, navigationevent-compose-android 1.1.0
- `androidx.profileinstaller`: profileinstaller 1.4.0
- `androidx.room`: room-common 2.8.5, room-common-jvm 2.8.5, room-ktx 2.8.5, room-runtime 2.8.5, room-runtime-android 2.8.5
- `androidx.savedstate`: savedstate 1.5.0, savedstate-android 1.5.0, savedstate-compose 1.5.0, savedstate-compose-android 1.5.0, savedstate-ktx 1.5.0
- `androidx.sqlite`: sqlite 2.6.2, sqlite-android 2.6.2, sqlite-framework 2.6.2, sqlite-framework-android 2.6.2
- `androidx.startup`: startup-runtime 1.2.0
- `androidx.tracing`: tracing 1.3.0, tracing-android 1.3.0, tracing-ktx 1.3.0
- `androidx.vectordrawable`: vectordrawable 1.1.0, vectordrawable-animated 1.1.0
- `androidx.versionedparcelable`: versionedparcelable 1.1.1
- `androidx.viewpager`: viewpager 1.0.0
- `androidx.window`: window 1.5.0, window-core 1.5.0, window-core-android 1.5.0
- `com.google.auto.value`: auto-value-annotations 1.6.3
- `com.google.code.findbugs`: jsr305 3.0.2
- `com.google.dagger`: dagger 2.59
- `com.google.errorprone`: error_prone_annotations 2.28.0
- `com.google.guava`: failureaccess 1.0.2, guava 33.3.1-android, listenablefuture 9999.0-empty-to-avoid-conflict-with-guava
- `com.google.j2objc`: j2objc-annotations 3.0.0
- `com.google.zxing`: core 3.6.0
- `com.squareup.okhttp3`: okhttp 5.5.1, okhttp-android 5.5.1
- `com.squareup.okio`: okio 3.18.1, okio-jvm 3.18.1
- `jakarta.inject`: jakarta.inject-api 2.0.1
- `javax.inject`: javax.inject 1
- `org.jetbrains`: annotations 23.0.0
- `org.jetbrains.kotlin`: kotlin-stdlib 2.5.0
- `org.jetbrains.kotlinx`: atomicfu 0.28.0, atomicfu-jvm 0.28.0, kotlinx-coroutines-android 1.11.0, kotlinx-coroutines-core 1.11.0, kotlinx-coroutines-core-jvm 1.11.0, kotlinx-serialization-core 1.7.3, kotlinx-serialization-core-jvm 1.7.3
- `org.jspecify`: jspecify 1.0.0
