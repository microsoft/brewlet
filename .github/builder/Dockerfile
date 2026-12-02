# Brewlet builder: every tool needed to build, test and release Brewlet.
# Built and published only by .github/workflows/builder-image.yml; the build
# context is the repository root. Every download is version- and hash-pinned;
# keep versions aligned with go.mod, the workflows and the fixture pins.
FROM ubuntu:24.04@sha256:261d8cb462e9e7dba34577fd5e443220b1d9cc650157958bbab4523a5c5124e2

ARG TARGETARCH
ARG DEBIAN_FRONTEND=noninteractive

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

# gcc/libc6-dev: go test -race and the Rust linker. apache2-utils: bcrypt htpasswd
# for the live delivery registry. php-cli: the PHP fixture probe. libicu74: .NET.
RUN apt-get update -q && \
    apt-get install -y -q --no-install-recommends \
      apache2-utils ca-certificates curl file gcc git gnupg jq libc6-dev libicu74 make \
      openssh-client php-cli python3 python3-venv rsync tar unzip xz-utils zstd && \
    rm -rf /var/lib/apt/lists/*

# brewlet-fetch URL ALGORITHM DIGEST OUTPUT downloads and verifies one file.
COPY --chmod=0755 <<'EOF' /usr/local/bin/brewlet-fetch
#!/bin/bash
set -euo pipefail
curl -fsSL --retry 3 -o "$4" "$1"
echo "$3  $4" | "$2sum" -c -
EOF

ARG GO_VERSION=1.26.0
ARG GO_SHA256_amd64=aac1b08a0fb0c4e0a7c1555beb7b59180b05dfc5a3d62e40e9de90cd42f88235
ARG GO_SHA256_arm64=bd03b743eb6eb4193ea3c3fd3956546bf0e3ca5b7076c8226334afe6b75704cd
RUN sha="GO_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz" sha256 "${!sha}" /tmp/go.tgz && \
    tar -C /usr/local -xzf /tmp/go.tgz && rm /tmp/go.tgz

ARG JDK_RELEASE=21.0.13.1+2
ARG JDK_SHA256_amd64=bb8a93f9ae6e7a693b2b721e85dbeff26ae1a77447985a8d7afcdd9c7cf6222e
ARG JDK_SHA256_arm64=8c72816a6b308842d5ed1f13e5826b69c567da4784f7238d7e800efa71fe54b1
RUN arch="$(case "$TARGETARCH" in amd64) echo x64 ;; arm64) echo aarch64 ;; esac)" && \
    sha="JDK_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-${JDK_RELEASE/+/%2B}/OpenJDK21U-jdk_${arch}_linux_hotspot_${JDK_RELEASE/+/_}.tar.gz" \
      sha256 "${!sha}" /tmp/jdk.tgz && \
    mkdir /opt/java && tar -C /opt/java --strip-components=1 -xzf /tmp/jdk.tgz && rm /tmp/jdk.tgz

ARG MAVEN_VERSION=3.9.16
ARG MAVEN_SHA512=831a8591fe20c8243b1dbe7d71e3244f31d1665b0804b2e825e38cbbe5ce0cafb8338851f90780735568773e0a6cd07bbec107cda0b896b008b861075358b6f6
RUN brewlet-fetch "https://archive.apache.org/dist/maven/maven-3/${MAVEN_VERSION}/binaries/apache-maven-${MAVEN_VERSION}-bin.tar.gz" \
      sha512 "$MAVEN_SHA512" /tmp/maven.tgz && \
    mkdir /opt/maven && tar -C /opt/maven --strip-components=1 -xzf /tmp/maven.tgz && rm /tmp/maven.tgz

ARG NODE_VERSION=24.23.0
ARG NODE_SHA256_amd64=2fc22187ff0f84142061112bb34fa8e1f5161172f0735b8aa98ba45917fa2369
ARG NODE_SHA256_arm64=2887a787e600588c0bac69748f8544b5627aff1e6957634225e6f59940297d7b
RUN arch="$(case "$TARGETARCH" in amd64) echo x64 ;; arm64) echo arm64 ;; esac)" && \
    sha="NODE_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${arch}.tar.xz" sha256 "${!sha}" /tmp/node.txz && \
    mkdir /opt/node && tar -C /opt/node --strip-components=1 -xJf /tmp/node.txz && rm /tmp/node.txz

# Matches integration-tests/fixtures/dotnet/global.json (rollForward: disable).
ARG DOTNET_SDK_VERSION=10.0.401
ARG DOTNET_SHA512_amd64=51c8b999af9e8dd9998c9edc5944e19a90788862068acd38694e098889054ce8c23d4f0c5cccfa16bf187d044562359e5ee69a9f8ad0bbe913ba90311fbce25b
ARG DOTNET_SHA512_arm64=58ace73ced6b4360754689a686bdfb8a317f4da6cb8bb416dbc7d0ba9f47e43e3c09f5eb1f1a1cfaacbd10df9558da4882bf2a5e195d6ab56a02c1f9f76102ed
RUN arch="$(case "$TARGETARCH" in amd64) echo x64 ;; arm64) echo arm64 ;; esac)" && \
    sha="DOTNET_SHA512_${TARGETARCH}" && \
    brewlet-fetch "https://builds.dotnet.microsoft.com/dotnet/Sdk/${DOTNET_SDK_VERSION}/dotnet-sdk-${DOTNET_SDK_VERSION}-linux-${arch}.tar.gz" \
      sha512 "${!sha}" /tmp/dotnet.tgz && \
    mkdir /opt/dotnet && tar -C /opt/dotnet -xzf /tmp/dotnet.tgz && rm /tmp/dotnet.tgz

# Matches examples/wasm/spin-component/rust-toolchain.toml.
ARG RUSTUP_VERSION=1.29.3
ARG RUSTUP_SHA256_amd64=b1c8cb14e30889e7e2999e6b69e62d9e9b9ffc0f4df8180564d306d9680e6c55
ARG RUSTUP_SHA256_arm64=9f608c142e0e38a78957d0661ba1dfaf0b6fb37184cfaa4b9a0aa57af6184282
ARG RUST_TOOLCHAIN=1.97.1
ENV RUSTUP_HOME=/opt/rust/rustup CARGO_HOME=/opt/rust/cargo
RUN arch="$(case "$TARGETARCH" in amd64) echo x86_64 ;; arm64) echo aarch64 ;; esac)" && \
    sha="RUSTUP_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://static.rust-lang.org/rustup/archive/${RUSTUP_VERSION}/${arch}-unknown-linux-gnu/rustup-init" \
      sha256 "${!sha}" /tmp/rustup-init && \
    chmod +x /tmp/rustup-init && \
    /tmp/rustup-init -y --no-modify-path --profile minimal --default-toolchain "$RUST_TOOLCHAIN" --target wasm32-wasip2 && \
    rm /tmp/rustup-init && chmod -R a+rwX /opt/rust

ARG DOCKER_VERSION=29.10.1
ARG DOCKER_SHA256_amd64=061642059fa7f2ed9b2f04a327a951cff4249585cf04b2661c2a6539197c9962
ARG DOCKER_SHA256_arm64=a38c8a9ef6d17bce07499bfd3a3688542274769dc3b4f75c06ea2705fe65053e
ARG BUILDX_VERSION=0.32.1
ARG BUILDX_SHA256_amd64=2bbc1b8ebc9a05287b01bc2fe6633ec5e2f53d58ee955ae69756d668e7098e5e
ARG BUILDX_SHA256_arm64=f03767cb0149759d409cd600b915bce764175ffda6eb3e86e14cc84a5637176a
RUN arch="$(case "$TARGETARCH" in amd64) echo x86_64 ;; arm64) echo aarch64 ;; esac)" && \
    sha="DOCKER_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://download.docker.com/linux/static/stable/${arch}/docker-${DOCKER_VERSION}.tgz" sha256 "${!sha}" /tmp/docker.tgz && \
    tar -C /usr/local/bin --strip-components=1 -xzf /tmp/docker.tgz docker/docker && rm /tmp/docker.tgz && \
    sha="BUILDX_SHA256_${TARGETARCH}" && mkdir -p /usr/local/lib/docker/cli-plugins && \
    brewlet-fetch "https://github.com/docker/buildx/releases/download/v${BUILDX_VERSION}/buildx-v${BUILDX_VERSION}.linux-${TARGETARCH}" \
      sha256 "${!sha}" /usr/local/lib/docker/cli-plugins/docker-buildx && \
    chmod +x /usr/local/lib/docker/cli-plugins/docker-buildx

ARG HELM_VERSION=3.19.0
ARG HELM_SHA256_amd64=a7f81ce08007091b86d8bd696eb4d86b8d0f2e1b9f6c714be62f82f96a594496
ARG HELM_SHA256_arm64=440cf7add0aee27ebc93fada965523c1dc2e0ab340d4348da2215737fc0d76ad
RUN sha="HELM_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://get.helm.sh/helm-v${HELM_VERSION}-linux-${TARGETARCH}.tar.gz" sha256 "${!sha}" /tmp/helm.tgz && \
    tar -C /usr/local/bin --strip-components=1 -xzf /tmp/helm.tgz "linux-${TARGETARCH}/helm" && rm /tmp/helm.tgz

ARG KUBECTL_VERSION=1.35.0
ARG KUBECTL_SHA256_amd64=a2e984a18a0c063279d692533031c1eff93a262afcc0afdc517375432d060989
ARG KUBECTL_SHA256_arm64=58f82f9fe796c375c5c4b8439850b0f3f4d401a52434052f2df46035a8789e25
RUN sha="KUBECTL_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" sha256 "${!sha}" /usr/local/bin/kubectl && \
    chmod +x /usr/local/bin/kubectl

ARG KIND_VERSION=0.33.0
ARG KIND_SHA256_amd64=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
ARG KIND_SHA256_arm64=20022bee6cfcd5086cb7234d218e3454e6090022f2a8f55d1fa7fcf42c3867a2
RUN sha="KIND_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://github.com/kubernetes-sigs/kind/releases/download/v${KIND_VERSION}/kind-linux-${TARGETARCH}" sha256 "${!sha}" /usr/local/bin/kind && \
    chmod +x /usr/local/bin/kind

ARG GH_VERSION=2.106.0
ARG GH_SHA256_amd64=a476449fa9625413c54a3734eded62e9e480e49f421ff08e7f3b3879c059a033
ARG GH_SHA256_arm64=5e8a0c51e1a8345f36bd0b8bb88604b6a5388df16f3ab3e3b9b6d794fa223a67
RUN sha="GH_SHA256_${TARGETARCH}" && \
    brewlet-fetch "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${TARGETARCH}.tar.gz" sha256 "${!sha}" /tmp/gh.tgz && \
    tar -C /usr/local/bin --strip-components=2 -xzf /tmp/gh.tgz "gh_${GH_VERSION}_linux_${TARGETARCH}/bin/gh" && rm /tmp/gh.tgz

# syft, oras and ghx at the exact versions and hashes the release workflows use.
COPY scripts/release_tools.py /tmp/release_tools.py
RUN python3 /tmp/release_tools.py --destination /usr/local/bin syft oras ghx && rm /tmp/release_tools.py

# Documentation dependencies live in a venv that shadows the system python3.
COPY site/requirements.txt /tmp/site-requirements.txt
RUN python3 -m venv /opt/python && \
    /opt/python/bin/pip install --no-cache-dir --disable-pip-version-check -r /tmp/site-requirements.txt && \
    rm /tmp/site-requirements.txt

ENV JAVA_HOME=/opt/java \
    MAVEN_HOME=/opt/maven \
    DOTNET_ROOT=/opt/dotnet \
    DOTNET_CLI_TELEMETRY_OPTOUT=1 \
    DOTNET_NOLOGO=1 \
    GOTOOLCHAIN=local \
    npm_config_cache=/opt/npm-cache \
    npm_config_update_notifier=false \
    PATH=/opt/python/bin:/opt/rust/cargo/bin:/usr/local/go/bin:/root/go/bin:/opt/java/bin:/opt/maven/bin:/opt/node/bin:/opt/dotnet:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# Populate the npm cache from the lockfile so `npm ci --offline` works in the image.
COPY site/notices/package.json site/notices/package-lock.json /tmp/site-notices/
RUN npm ci --ignore-scripts --no-audit --no-fund --prefix /tmp/site-notices && \
    rm -rf /tmp/site-notices/node_modules && \
    npm ci --offline --ignore-scripts --no-audit --no-fund --prefix /tmp/site-notices && \
    rm -rf /tmp/site-notices && \
    chmod -R a+rwX /opt/npm-cache

# Checkouts mounted from the host are owned by another user.
RUN git config --system --add safe.directory '*'

# Fail the image build if any tool is missing or reports an unexpected version.
RUN go version | grep -F "go${GO_VERSION} " && \
    java -version 2>&1 | grep -F "\"${JDK_RELEASE%%+*}" && \
    mvn -v | grep -F "Apache Maven ${MAVEN_VERSION} " && \
    node --version | grep -Fx "v${NODE_VERSION}" && \
    dotnet --version | grep -Fx "${DOTNET_SDK_VERSION}" && \
    rustc --version | grep -F "rustc ${RUST_TOOLCHAIN} " && \
    rustup target list --installed | grep -Fx wasm32-wasip2 && \
    python3 --version | grep -F "Python 3.12." && \
    mkdocs --version && \
    docker --version | grep -F "${DOCKER_VERSION}" && \
    docker buildx version | grep -F "v${BUILDX_VERSION}" && \
    helm version --short | grep -F "v${HELM_VERSION}" && \
    kubectl version --client | grep -F "v${KUBECTL_VERSION}" && \
    kind version | grep -F "v${KIND_VERSION}" && \
    gh --version | grep -F "${GH_VERSION}" && \
    syft version && oras version && command -v ghx && \
    php -r 'exit(function_exists("posix_getuid") ? 0 : 1);' && \
    command -v htpasswd make gcc git curl jq

WORKDIR /workspace
