FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS check
WORKDIR /native
RUN apt-get update -qq && apt-get install -y --no-install-recommends tcl-dev libssl-dev >/dev/null
ADD --checksum=sha256:caa05dc47d87800af28ae83c7185d4adbcb9406ec3f66b8e4c9110b6687a11ca https://codeload.github.com/sqlcipher/sqlcipher/tar.gz/367f8d64f4252a7c1dd478a56ebe4b31c66b1867 /native/src.tar.gz
RUN tar xzf src.tar.gz --strip-components=1 && ./configure --with-tempstore=always --enable-fts5 \
    --disable-load-extension --disable-tcl \
    CFLAGS="-O2 -DSQLITE_HAS_CODEC -DSQLITE_EXTRA_INIT=sqlcipher_extra_init -DSQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown" \
    LDFLAGS="-lcrypto" && make -j2 sqlite3.c \
    && mkdir -p /opt/vault/lib /opt/vault/include \
    && cc -O2 -fPIC -shared -DSQLITE_HAS_CODEC -DSQLITE_ENABLE_FTS5 -DSQLITE_THREADSAFE=1 \
       -DSQLITE_TEMP_STORE=3 -DSQLITE_OMIT_LOAD_EXTENSION \
       -DSQLITE_EXTRA_INIT=sqlcipher_extra_init -DSQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown \
       sqlite3.c -o /opt/vault/lib/libsqlite3.so -lcrypto -lm -ldl -lpthread \
    && cp sqlite3.h /opt/vault/include/

FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS test
WORKDIR /src
COPY --from=check /opt/vault /opt/vault
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY portal/ ./portal/
COPY cmd/handsetbridge-gateway/*.go ./cmd/handsetbridge-gateway/
ENV CGO_ENABLED=1 \
    CGO_CFLAGS="-I/opt/vault/include" \
    CGO_LDFLAGS="-L/opt/vault/lib" \
    LD_LIBRARY_PATH=/opt/vault/lib
RUN go test -race -tags 'libsqlite3 sqlite_omit_load_extension' -count=1 ./... && \
    go vet -tags 'libsqlite3 sqlite_omit_load_extension' ./...

FROM test AS build
ARG VERSION=dev
ARG EXPERIMENTAL_WHATSAPP=false
COPY --from=check /native/LICENSE.md /out/licenses/sqlcipher/LICENSE.md
COPY --from=check /native/SQLITE_LICENSE.md /out/licenses/sqlite/SQLITE_LICENSE.md
RUN tags='libsqlite3 sqlite_omit_load_extension' \
    && if [ "$EXPERIMENTAL_WHATSAPP" = true ]; then tags="$tags experimental_whatsapp"; fi \
    && go build -tags "$tags" \
    -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/handsetbridge-gateway ./cmd/handsetbridge-gateway \
    && cp "$(go env GOROOT)/LICENSE" /out/licenses/go-LICENSE \
    && go list -tags 'libsqlite3 sqlite_omit_load_extension' -deps \
       -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Dir}}{{end}}{{end}}' ./cmd/handsetbridge-gateway \
       | sort -u | while IFS='|' read -r path dir; do \
           mkdir -p "/out/licenses/$path" \
           && find "$dir" -maxdepth 1 -type f \( -iname 'LICEN[CS]E*' -o -iname 'COPYING*' -o -iname 'NOTICE*' -o -iname 'PATENTS*' \) \
              -exec cp {} "/out/licenses/$path/" \; \
           && ls "/out/licenses/$path" | grep -q . || { echo "no license file for $path" >&2; exit 1; }; \
         done

FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS runtime
ARG VERSION=dev
LABEL org.opencontainers.image.title="HandsetBridge Gateway" \
      org.opencontainers.image.description="Self-hosted gateway that lets AI agents and apps use SMS on your own Android phones" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}"
RUN apt-get update -qq && apt-get install -y --no-install-recommends \
    ca-certificates libssl3 \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system --gid 10001 handsetbridge \
    && useradd --system --uid 10001 --gid handsetbridge --home-dir /data --no-create-home handsetbridge \
    && mkdir -p /data /tls /secrets /opt/vault/lib \
    && chown 10001:10001 /data /secrets \
    && chmod 0700 /data /secrets
COPY --from=build /out/handsetbridge-gateway /usr/local/bin/handsetbridge-gateway
COPY --from=build /out/licenses /usr/share/licenses/handsetbridge-gateway
COPY --from=check /opt/vault/lib/libsqlite3.so /opt/vault/lib/libsqlite3.so
ENV LD_LIBRARY_PATH=/opt/vault/lib
WORKDIR /data
USER 10001:10001
EXPOSE 8443 9443
ENTRYPOINT ["/usr/local/bin/handsetbridge-gateway"]
