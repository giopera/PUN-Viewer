# CSCS backend (Go): one static binary for the API and the worker.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/cscs ./cmd/cscs \
 && ln -s cscs /out/punviewer-updater \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/cscs /out/punviewer-updater /usr/local/bin/
# Same uid as the earlier Python image, so the existing /data volume stays writable.
COPY --from=build --chown=10001:10001 /out/data /data
USER 10001:10001
ENV DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 8000
ENTRYPOINT ["/usr/local/bin/cscs"]
CMD ["serve"]
