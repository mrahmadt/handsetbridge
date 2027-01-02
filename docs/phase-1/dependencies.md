# Phase 1 dependency/license inventory

As observed 2026-12-10. This is a **scoped prototype inventory**, not a complete
release SBOM. The approved [Apache-2.0 license](../../LICENSE) covers HandsetBridge project code. No prior-art
source was copied. Generated Gradle wrapper headers are preserved.

Versions below are resolved versions, not just requested Gradle versions.
Runtime Android licenses were read from the corresponding Google Maven or
Maven Central POM; Hamcrest's license is inherited from its parent POM.

| Component | Resolved version | License | Scope |
|---|---|---|---|
| coder/websocket | 1.8.16 | ISC | Go probe runtime; sole external Go module |
| OkHttp / okhttp-android | 5.5.1 | Apache-2.0 | Android runtime |
| Okio / okio-jvm | 3.18.1 | Apache-2.0 | Android runtime |
| Kotlin stdlib | 2.2.21 | Apache-2.0 | Android runtime; compiler baseline differs |
| JetBrains annotations | 13.0 | Apache-2.0 | Android dependency graph |
| AndroidX annotation / annotation-jvm | 1.10.0 | Apache-2.0 | Android runtime |
| AndroidX startup-runtime | 1.2.0 | Apache-2.0 | Android runtime |
| AndroidX tracing | 1.0.0 | Apache-2.0 | Android runtime and resolved test graph |
| JUnit | 4.13.2 | EPL-1.0 | JVM/instrumentation tests only; not release APK |
| Hamcrest core | 1.3 | BSD-3-Clause (parent: New BSD) | Tests only |
| AndroidX test runner | 1.7.0 | Apache-2.0 | Instrumentation APK only |
| AndroidX test monitor | 1.8.0 | Apache-2.0 | Instrumentation APK only |
| AndroidX test services storage | 1.6.0 | Apache-2.0 | Instrumentation APK only |
| jsonschema | 4.25.1 | MIT | Python contract tests only |
| attrs | 26.1.0 | MIT | Python test dependency |
| jsonschema-specifications | 2025.9.1 | MIT | Python test dependency |
| referencing | 0.36.2 | MIT | Python test dependency |
| rpds-py | 0.27.1 | MIT | Python test dependency |
| typing_extensions | 4.16.0 | PSF-2.0 | Python test dependency |
| SQLCipher Community / OpenSSL | 4.21.0 / Debian bookworm libcrypto | [BSD-style terms](https://github.com/sqlcipher/sqlcipher/blob/367f8d64f4252a7c1dd478a56ebe4b31c66b1867/LICENSE.md) / Apache-2.0 for OpenSSL 3 | Storage test builder only; not in the sink image |
| mattn/go-sqlite3 | 1.14.53 | MIT | Storage test only; compiled against the pinned SQLCipher |
| Official MCP Go SDK | 1.9.1 | [Upstream transition terms: Apache-2.0 and remaining MIT code](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.1/LICENSE) | Client/transport test only; transitive versions in [go.mod](../../prototype/mcp-lab/go.mod) |

Dependency declaration files: [Go](../../prototype/gateway/go.mod),
[Go sums](../../prototype/gateway/go.sum),
[Android feasibility probe](../../prototype/android/app/build.gradle.kts),
[production Android app](../../android-app/app/build.gradle.kts),
[schema tests](../../prototype/contracts/requirements.txt).
Python transitive versions reflect this run and are not locked by that file.
No claim of a fully locked or independently reproducible release is made.

The production Android app currently resolves Activity Compose 1.13.0,
Compose UI 1.13.1, and Material 3 1.5.0 from Compose BOM 2026.12.00. These
AndroidX components are Apache-2.0. Its test-only `org.json:json:20250517`
dependency is public domain; JUnit remains test-only. This is a direct
dependency note, not a complete production APK inventory or SBOM.

License evidence:

- [coder/websocket ISC](https://github.com/coder/websocket/blob/v1.8.16/LICENSE.txt)
- [OkHttp POM](https://repo.maven.apache.org/maven2/com/squareup/okhttp3/okhttp-android/5.5.1/okhttp-android-5.5.1.pom)
- [Okio POM](https://repo.maven.apache.org/maven2/com/squareup/okio/okio-jvm/3.18.1/okio-jvm-3.18.1.pom)
- [Kotlin POM](https://repo.maven.apache.org/maven2/org/jetbrains/kotlin/kotlin-stdlib/2.2.21/kotlin-stdlib-2.2.21.pom)
- [JetBrains annotations POM](https://repo.maven.apache.org/maven2/org/jetbrains/annotations/13.0/annotations-13.0.pom)
- [AndroidX annotation POM](https://dl.google.com/dl/android/maven2/androidx/annotation/annotation-jvm/1.10.0/annotation-jvm-1.10.0.pom),
  [startup](https://dl.google.com/dl/android/maven2/androidx/startup/startup-runtime/1.2.0/startup-runtime-1.2.0.pom),
  [tracing](https://dl.google.com/dl/android/maven2/androidx/tracing/tracing/1.0.0/tracing-1.0.0.pom)
- [JUnit POM](https://repo.maven.apache.org/maven2/junit/junit/4.13.2/junit-4.13.2.pom),
  [Hamcrest parent](https://repo.maven.apache.org/maven2/org/hamcrest/hamcrest-parent/1.3/hamcrest-parent-1.3.pom)
- [Test runner POM](https://dl.google.com/dl/android/maven2/androidx/test/runner/1.7.0/runner-1.7.0.pom),
  [monitor](https://dl.google.com/dl/android/maven2/androidx/test/monitor/1.8.0/monitor-1.8.0.pom),
  [storage](https://dl.google.com/dl/android/maven2/androidx/test/services/storage/1.6.0/storage-1.6.0.pom)
- Production Android [Activity Compose POM](https://dl.google.com/dl/android/maven2/androidx/activity/activity-compose/1.13.0/activity-compose-1.13.0.pom)
  and [Material 3 POM](https://dl.google.com/dl/android/maven2/androidx/compose/material3/material3-android/1.5.0/material3-android-1.5.0.pom),
  [Compose UI POM](https://dl.google.com/dl/android/maven2/androidx/compose/ui/ui-android/1.13.1/ui-android-1.13.1.pom),
  and [org.json POM](https://repo.maven.apache.org/maven2/org/json/json/20250517/json-20250517.pom)
- Python licenses above were read from installed distribution metadata.
  [jsonschema release](https://pypi.org/project/jsonschema/4.25.1/)

Build environment: Gradle 9.3.1, AGP 9.1.1 with built-in Kotlin 2.2.10,
Temurin JDK 17.0.20, Android SDK 37.0/build tools 37.0.0, Go 1.27.5.
Gradle's distribution checksum is pinned in the wrapper. Go module checksums
are recorded. AGP/Gradle/JDK/SDK and their complete build-time transitive
notices have **not** been audited as a distribution bundle.

Permissive runtime dependencies are consistent with the selected Apache
project license, subject to retaining copyright/license/NOTICE obligations.
Test-only JUnit remains EPL-1.0, not relicensed Apache. These findings do not
approve license terms for future dependencies.

Before release: resolve and lock the complete graphs, generate an SBOM from the
actual APK and both container architectures, inventory native SQLCipher/SQLite,
MCP SDK, OAuth framework, base images and UI dependencies, include all notices
and required source/license materials, and independently compare clean unsigned
builds. The separate Phase 2 gateway now bundles the MCP Apps UI; its npm
package notices ship in the gateway image and are listed in the root
`THIRD_PARTY_NOTICES.md`. The storage and MCP experiments do not add
dependencies to the receipt sink. The sink image contains the Go binary and no
build tools. A complete binary SBOM remains necessary before redistribution.
Room and an OAuth authorization-server framework are not
installed product dependencies yet. Compose Material 3 and Activity Compose
are runtime dependencies of the separate production Android app.
