# syntax=docker/dockerfile:1
# Base-image registries. The defaults are Harbor's caches of Docker Hub and gcr.io; CI
# builds pass the upstream registries.
ARG DOCKERHUB_REGISTRY=harbor.astera.sh/dockerhub-cache
ARG GCR_REGISTRY=harbor.astera.sh/gcr-cache

FROM ${DOCKERHUB_REGISTRY}/golang:1.26-alpine AS builder
WORKDIR /src/backend

COPY tools/go.mod tools/go.sum ./tools/
RUN cd tools && GOWORK=off go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen

COPY go.mod go.sum ./
COPY --from=lib go.mod go.sum /src/lib/
RUN GOWORK=off go mod download

COPY . .
COPY --from=lib . /src/lib/
RUN GOWORK=off go generate ./...
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /server ./cmd/server
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /checksum-job ./cmd/checksum-job
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /archive-rederive-job ./cmd/archive-rederive-job
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /model-compounds-job ./cmd/model-compounds-job
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /coordinate-index-job ./cmd/coordinate-index-job
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /archive-worker ./cmd/archive-worker
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /altloc-recompute ./cmd/altloc-recompute
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /archive-import-job ./cmd/archive-import-job
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /metric-software-fill ./cmd/metric-software-fill
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /archive-annotations-job ./cmd/archive-annotations-job
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /coordinate-refresh ./cmd/coordinate-refresh

FROM ${GCR_REGISTRY}/distroless/static-debian13:nonroot
WORKDIR /app
COPY --from=builder /server /app/server
COPY --from=builder /checksum-job /app/checksum-job
COPY --from=builder /archive-rederive-job /app/archive-rederive-job
COPY --from=builder /model-compounds-job /app/model-compounds-job
COPY --from=builder /coordinate-index-job /app/coordinate-index-job
COPY --from=builder /archive-worker /app/archive-worker
COPY --from=builder /altloc-recompute /app/altloc-recompute
COPY --from=builder /archive-import-job /app/archive-import-job
COPY --from=builder /metric-software-fill /app/metric-software-fill
COPY --from=builder /archive-annotations-job /app/archive-annotations-job
COPY --from=builder /coordinate-refresh /app/coordinate-refresh
COPY --from=builder /src/backend/config /app/config
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/app/server"]
