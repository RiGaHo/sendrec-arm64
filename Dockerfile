# syntax=docker/dockerfile:1
ARG BASE_IMAGE=runtime-base
ARG ALPINE_IMAGE=alpine:3.21

FROM ${ALPINE_IMAGE} AS whisper
RUN apk add --no-cache build-base cmake git
WORKDIR /build
# whisper.cpp v1.8.3
RUN git init . && \
    git fetch --depth 1 https://github.com/ggml-org/whisper.cpp.git 2eeeba56e9edd762b4b38467bab96c2517163158 && \
    git checkout --detach FETCH_HEAD && \
    cmake -B build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
      -DGGML_NATIVE=OFF -DGGML_OPENMP=OFF -DWHISPER_BUILD_TESTS=OFF && \
    cmake --build build --target whisper-cli -j"$(nproc)"

FROM ${ALPINE_IMAGE} AS runtime-base
RUN apk add --no-cache ca-certificates ffmpeg libstdc++ && \
    addgroup -S -g 10001 sendrec && adduser -S -D -H -u 10001 -G sendrec sendrec
WORKDIR /app
COPY --from=whisper /build/build/bin/whisper-cli /usr/local/bin/whisper-cli
COPY --from=whisper /build/LICENSE /usr/share/licenses/whisper.cpp/LICENSE
RUN mkdir -p /app/models /usr/share/licenses/rnnoise && \
    wget -q -O /app/models/std.rnnn https://raw.githubusercontent.com/richardpl/arnndn-models/c670d8220c9db2667f0879541f9dd80bc5abfbdc/std.rnnn && \
    wget -q -O /usr/share/licenses/rnnoise/COPYING https://raw.githubusercontent.com/xiph/rnnoise/v0.1/COPYING && \
    test -s /app/models/std.rnnn && test -s /usr/share/licenses/rnnoise/COPYING
USER 10001:10001

# Application build stages
# Build frontend
FROM --platform=$BUILDPLATFORM node:24-alpine AS frontend
ENV PNPM_CONFIG_STRICT_DEP_BUILDS=false
WORKDIR /app/web
COPY web/package.json web/pnpm-lock.yaml* ./
RUN corepack enable && pnpm install --frozen-lockfile
COPY web/ .
RUN pnpm build

# Stage 2: Build Go binary
FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine AS backend
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /app/web/dist ./web/dist
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -ldflags="-s -w -X main.version=${VERSION}" -o sendrec ./cmd/sendrec

# Stage 3: Final image (base includes whisper-cli, ffmpeg, RNNoise model)
FROM ${BASE_IMAGE}
WORKDIR /app
COPY --chmod=644 LICENSE /usr/share/licenses/sendrec/LICENSE
COPY --from=backend /app/sendrec .
# --chmod: a checkout made under a strict umask (077, or 027 on hardened
# hosts) leaves the script unreadable to the sendrec user, and the container
# restart-loops on "Permission denied".
COPY --chmod=755 docker-entrypoint.sh .
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["./docker-entrypoint.sh"]
CMD ["./sendrec"]
