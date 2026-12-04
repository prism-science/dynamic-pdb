# syntax=docker/dockerfile:1
# The mmtbx job image: the pinned cctbx environment, the Python scripts the jobs run, and one Go
# binary per mmtbx job. Build context: backend/, plus --build-context lib=lib.
# The base-image defaults are Harbor's cache of Docker Hub; CI builds and the integration test
# pass the Docker Hub images.
ARG GO_IMAGE=harbor.astera.sh/dockerhub-cache/golang:1.26-alpine
ARG RUNTIME_IMAGE=harbor.astera.sh/dockerhub-cache/mambaorg/micromamba:2.10.0-debian13-slim

FROM ${GO_IMAGE} AS builder
WORKDIR /src/backend

COPY go.mod go.sum ./
COPY --from=lib go.mod go.sum /src/lib/
RUN GOWORK=off go mod download

COPY . .
COPY --from=lib . /src/lib/
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags='-s -w' -o /model-rscc-job ./cmd/model-rscc-job

# The cctbx environment and the scripts, without any Go binary. Pilots run this stage alone:
# docker build --target mmtbx-env ...
FROM ${RUNTIME_IMAGE} AS mmtbx-env
ARG TARGETARCH
COPY --chown=$MAMBA_USER:$MAMBA_USER mmtbx/conda-linux-64.lock mmtbx/conda-linux-aarch64.lock /tmp/
RUN case "$TARGETARCH" in \
      amd64) lockfile=/tmp/conda-linux-64.lock ;; \
      arm64) lockfile=/tmp/conda-linux-aarch64.lock ;; \
      *) echo "no lockfile for architecture '$TARGETARCH'" >&2; exit 1 ;; \
    esac \
    && micromamba install --yes --name base --file "$lockfile" \
    && micromamba clean --all --yes \
    && rm /tmp/conda-linux-64.lock /tmp/conda-linux-aarch64.lock
ENV PATH=/opt/conda/bin:$PATH \
    PYTHONDONTWRITEBYTECODE=1 \
    OMP_NUM_THREADS=1
WORKDIR /app
COPY --chown=$MAMBA_USER:$MAMBA_USER mmtbx/scripts /app/mmtbx
ENTRYPOINT []
CMD ["python", "/app/mmtbx/model_rscc.py", "--help"]

FROM mmtbx-env
COPY --from=builder /model-rscc-job /app/model-rscc-job
COPY config /app/config
USER $MAMBA_USER
CMD ["/app/model-rscc-job"]
