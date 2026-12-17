# syntax=docker/dockerfile:1
# The build stage runs on the builder's own architecture and cross-compiles,
# so multi-platform builds need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.26.12 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /stonksnitch ./cmd/stonksnitch

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /stonksnitch /stonksnitch
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/stonksnitch"]
CMD ["serve"]
