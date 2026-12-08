FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH:-amd64} go build \
    -ldflags="-s -w" \
    -trimpath \
    -o /out/gemini-web2api .

FROM alpine:3.22.2

RUN addgroup -S -g 65532 gemini && \
    adduser -S -D -H -h /data -u 65532 -G gemini gemini && \
    mkdir /data && chown 65532:65532 /data && chmod 0700 /data

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
WORKDIR /app
COPY --from=builder /out/gemini-web2api /app/gemini-web2api

ENV TIKTOKEN_CACHE_DIR=/tmp/tiktoken
USER 65532:65532
EXPOSE 4981

ENTRYPOINT ["/app/gemini-web2api"]
CMD ["--db", "/data/gemini.db", "--port", "4981"]
