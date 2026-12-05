# --- build: static binary, no cgo ---
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /laundry . \
 && mkdir -p /out/data && chown 65534:65534 /out/data

# --- run: empty image + certs + binary (~10 MB) ---
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /laundry /laundry
COPY --from=build --chown=65534:65534 /out/data /data
USER 65534:65534
ENV DATA_DIR=/data LISTEN=:8080
EXPOSE 8080
HEALTHCHECK --interval=1m --timeout=5s CMD ["/laundry", "-healthcheck"]
ENTRYPOINT ["/laundry"]
