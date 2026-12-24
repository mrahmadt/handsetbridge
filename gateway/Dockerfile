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
RUN go build -tags 'libsqlite3 sqlite_omit_load_extension' \
    -trimpath -ldflags="-s -w" -o /out/handsetbridge-gateway ./cmd/handsetbridge-gateway

FROM debian:bookworm-slim AS runtime
RUN apt-get update -qq && apt-get install -y --no-install-recommends \
    ca-certificates curl libssl3 \
    && groupadd --system --gid 10001 handsetbridge \
    && useradd --system --uid 10001 --gid handsetbridge --home-dir /data --no-create-home handsetbridge \
    && mkdir -p /data /tls /secrets /opt/vault/lib \
    && chown 10001:10001 /data /secrets \
    && chmod 0700 /data /secrets
COPY --from=build /out/handsetbridge-gateway /usr/local/bin/handsetbridge-gateway
COPY --from=check /opt/vault/lib/libsqlite3.so /opt/vault/lib/libsqlite3.so
ENV LD_LIBRARY_PATH=/opt/vault/lib
WORKDIR /data
USER 10001:10001
EXPOSE 8443 9443
ENTRYPOINT ["/usr/local/bin/handsetbridge-gateway"]
