# syntax=docker/dockerfile:1
# The mmtbx job image: the pinned cctbx environment, the Python scripts the jobs run, and one Go
# binary per mmtbx job. Build context: backend/, plus --build-context lib=lib.
# The base-image defaults are Harbor's cache of Docker Hub; CI builds and the integration test
# pass the Docker Hub images.
ARG GO_IMAGE=harbor.astera.sh/dockerhub-cache/golang:1.26-alpine
ARG RUNTIME_IMAGE=harbor.astera.sh/dockerhub-cache/mambaorg/micromamba:2.10.0-debian13-slim
ARG TOOLS_IMAGE=harbor.astera.sh/dockerhub-cache/debian:trixie-slim

# MolProbity's tools, which cctbx-base does not ship: Reduce and Probe built from source, Reduce's
# het dictionary, the Top8000 rotamer and Ramachandran grids, and the few GeoStd files rotalyze's
# monomer-library server reads. Each source is fetched at an exact commit, so the commit is the
# checksum; scripts/molprobity.py records the commits with every value.
#   Reduce          github.com/rlabduke/reduce          v4.17      Apache-2.0
#   Probe           github.com/rlabduke/probe           2.27       Apache-2.0
#   Top8000 grids   github.com/rlabduke/reference_data             CC-BY-4.0
#   GeoStd subset   github.com/phenix-project/geostd               BSD-3-Clause (LBNL)
# Only the two binaries, the data and the licence files reach the image.
FROM ${TOOLS_IMAGE} AS molprobity-tools
ARG REDUCE_COMMIT=6749e64de95fd37bc552014c03a0ababba8a8ef3
ARG PROBE_COMMIT=f3e0fadd3986d228f3b37c17f4ec20a7391daf37
ARG REFERENCE_DATA_COMMIT=7b0c33dd2885380f44c49ede639d84d5e87abad9
ARG GEOSTD_COMMIT=9003636d676d4602523673d7f4578135cf38ebcb
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates cmake g++ gcc git make \
    && rm -rf /var/lib/apt/lists/*
RUN fetch() { \
      repo="$1"; commit="$2"; dir="$3"; shift 3; \
      git init -q "$dir" \
      && git -C "$dir" remote add origin "https://github.com/${repo}.git" \
      && if [ "$#" -gt 0 ]; then git -C "$dir" sparse-checkout set --no-cone "$@"; fi \
      && git -C "$dir" fetch -q --depth 1 --filter=blob:none origin "$commit" \
      && git -C "$dir" checkout -q FETCH_HEAD \
      && test "$(git -C "$dir" rev-parse HEAD)" = "$commit"; \
    } \
    && fetch rlabduke/reduce "$REDUCE_COMMIT" /src/reduce \
    && fetch rlabduke/probe "$PROBE_COMMIT" /src/probe \
    && fetch rlabduke/reference_data "$REFERENCE_DATA_COMMIT" /src/reference_data \
         /Top8000/Top8000_rotamer_pct_contour_grids/ /Top8000/Top8000_ramachandran_pct_contour_grids/ /LICENSE \
    && fetch phenix-project/geostd "$GEOSTD_COMMIT" /src/geostd \
         /list/mon_lib_list.cif /list/geostd_list.cif /rna_dna/ /LICENSE.txt /COPYRIGHT.txt
# Reduce compiles the het dictionary's path in.
RUN cmake -S /src/reduce -B /build/reduce -DCMAKE_BUILD_TYPE=Release \
      -DCMAKE_INSTALL_PREFIX=/opt/molprobity \
      -DHET_DICTIONARY=/opt/molprobity/share/reduce_wwPDB_het_dict.txt \
      -DHET_DICTOLD=/opt/molprobity/share/reduce_het_dict.txt \
    && cmake --build /build/reduce -j"$(nproc)" --target reduce \
    && cmake --install /build/reduce \
    && cmake -S /src/probe -B /build/probe -DCMAKE_BUILD_TYPE=Release \
    && cmake --build /build/probe -j"$(nproc)" \
    && install -D -m 0755 /build/probe/probe /opt/molprobity/bin/probe \
    && install -D -m 0644 /src/reduce/LICENSE /opt/molprobity/licenses/reduce-LICENSE \
    && install -D -m 0644 /src/reduce/NOTICE /opt/molprobity/licenses/reduce-NOTICE \
    && install -D -m 0644 /src/probe/LICENSE.txt /opt/molprobity/licenses/probe-LICENSE \
    && install -D -m 0644 /src/reference_data/LICENSE /opt/molprobity/licenses/reference_data-LICENSE \
    && install -D -m 0644 /src/geostd/LICENSE.txt /opt/molprobity/licenses/geostd-LICENSE \
    && install -D -m 0644 /src/geostd/COPYRIGHT.txt /opt/molprobity/licenses/geostd-COPYRIGHT \
    && mkdir -p /opt/molprobity/geostd/list /opt/molprobity/geostd/rna_dna /opt/molprobity/rotarama_data \
    && cp /src/geostd/list/mon_lib_list.cif /src/geostd/list/geostd_list.cif /opt/molprobity/geostd/list/ \
    && cp /src/geostd/rna_dna/chain_link_rna2p.cif /src/geostd/rna_dna/chain_link_rna3p.cif \
          /src/geostd/rna_dna/mod_rna2p.cif /src/geostd/rna_dna/mod_rna3p.cif \
          /src/geostd/rna_dna/mod_rna2p_pur.cif /src/geostd/rna_dna/mod_rna3p_pur.cif \
          /src/geostd/rna_dna/mod_rna2p_pyr.cif /src/geostd/rna_dna/mod_rna3p_pyr.cif \
          /opt/molprobity/geostd/rna_dna/ \
    && cp /src/reference_data/Top8000/Top8000_rotamer_pct_contour_grids/*.data \
          /src/reference_data/Top8000/Top8000_ramachandran_pct_contour_grids/*.data \
          /opt/molprobity/rotarama_data/ \
    && printf '{"reduce_commit":"%s","probe_commit":"%s","reference_data_commit":"%s","geostd_commit":"%s"}\n' \
         "$REDUCE_COMMIT" "$PROBE_COMMIT" "$REFERENCE_DATA_COMMIT" "$GEOSTD_COMMIT" > /opt/molprobity/VERSIONS.json
COPY mmtbx/molprobity/molprobity.reduce /opt/molprobity/bin/molprobity.reduce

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
# MolProbity's tools, registered with the conda cctbx (root: it changes the environment's pickled
# module list) and the rotamer grids pickled once here instead of at every run.
COPY --from=molprobity-tools /opt/molprobity /opt/molprobity
COPY mmtbx/molprobity/register_molprobity_tools.py /tmp/
USER root
RUN chmod 0755 /opt/molprobity/bin/molprobity.reduce \
    && python /tmp/register_molprobity_tools.py \
    && mmtbx.rebuild_rotarama_cache > /tmp/rotarama.log \
    && rm /tmp/register_molprobity_tools.py /tmp/rotarama.log
USER $MAMBA_USER
WORKDIR /app
COPY --chown=$MAMBA_USER:$MAMBA_USER mmtbx/scripts /app/mmtbx
ENTRYPOINT []
CMD ["python", "/app/mmtbx/model_rscc.py", "--help"]

FROM mmtbx-env
COPY --from=builder /model-rscc-job /app/model-rscc-job
COPY config /app/config
USER $MAMBA_USER
CMD ["/app/model-rscc-job"]
