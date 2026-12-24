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
WORKDIR /check
ENV CGO_ENABLED=1 CGO_CFLAGS="-I/opt/vault/include" CGO_LDFLAGS="-L/opt/vault/lib" LD_LIBRARY_PATH=/opt/vault/lib
COPY go.mod go.sum ./
RUN go mod download
COPY storage_test.go ./
RUN go test -tags 'libsqlite3 sqlite_omit_load_extension' -count=1 -v ./... >/proof.txt && cat /proof.txt || { cat /proof.txt; exit 1; }

# The only exported artifact is a test report. No image is published or started.
FROM scratch
COPY --from=check /proof.txt /proof.txt
