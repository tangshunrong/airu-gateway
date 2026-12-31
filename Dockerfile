# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
ARG TARGETOS=linux
ARG TARGETARCH=amd64
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w" -o /out/airu .

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /
COPY --from=build /out/airu /usr/local/bin/airu
COPY configs/minimal.json /etc/airu/config.json
VOLUME ["/var/lib/airu"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 CMD ["/usr/local/bin/airu", "--healthcheck", "--host", "127.0.0.1", "--port", "8080"]
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/airu"]
CMD ["--config", "/etc/airu/config.json", "--data-dir", "/var/lib/airu", "--port", "8080", "--host", "0.0.0.0"]
