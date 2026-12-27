# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:22-alpine3.25 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY migrations/ migrations/
COPY docs/ docs/
COPY web/embed.go web/
COPY --from=web /src/web/dist web/dist
ARG TARGETOS TARGETARCH VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X aktenfuchs/internal/app.Version=$VERSION" \
      -o /out/aktenfuchs ./cmd/aktenfuchs

FROM alpine:3.25
# font-liberation is for PDFs that do not embed their fonts.
RUN apk add --no-cache ca-certificates-bundle font-liberation poppler-utils qpdf tzdata \
      tesseract-ocr tesseract-ocr-data-deu tesseract-ocr-data-eng tesseract-ocr-data-osd \
 && addgroup -g 10001 aktenfuchs \
 && adduser -D -H -u 10001 -G aktenfuchs -h /tmp aktenfuchs \
 && install -d -o 10001 -g 10001 /data /data/exports /data/watch
COPY --from=build /out/aktenfuchs /usr/local/bin/aktenfuchs
# The root file system can be read-only. Only /tmp needs to be writable, and
# /data if watch folders or exports are used.
ENV HOME=/tmp
USER 10001:10001
WORKDIR /tmp
# web, metrics and probes, SMTP, SMTP with implicit TLS
EXPOSE 8080 9090 2525 2465
ENTRYPOINT ["aktenfuchs"]
CMD ["serve"]
