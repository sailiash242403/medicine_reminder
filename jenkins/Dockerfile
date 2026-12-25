FROM jenkins/jenkins:2.580.3-lts-jdk21

USER root

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
    docker-cli curl git ca-certificates tar && \
    rm -rf /var/lib/apt/lists/*

# Install Go 1.27.5
ARG GO_VERSION=1.27.5

RUN ARCH=$(dpkg --print-architecture) && \
    case "$ARCH" in \
      amd64) GOARCH=amd64 ;; \
      arm64) GOARCH=arm64 ;; \
      *) echo "Unsupported architecture: $ARCH"; exit 1 ;; \
    esac && \
    curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${GOARCH}.tar.gz" \
    -o /tmp/go.tar.gz && \
    tar -C /usr/local -xzf /tmp/go.tar.gz && \
    rm /tmp/go.tar.gz

ENV PATH="/usr/local/go/bin:${PATH}"

# Install kubectl
RUN ARCH=$(dpkg --print-architecture) && \
    case "$ARCH" in \
      amd64) KARCH=amd64 ;; \
      arm64) KARCH=arm64 ;; \
      *) echo "Unsupported architecture: $ARCH"; exit 1 ;; \
    esac && \
    curl -fsSLo /usr/local/bin/kubectl \
    "https://dl.k8s.io/release/$(curl -fsSL https://dl.k8s.io/release/stable.txt)/bin/linux/${KARCH}/kubectl" && \
    chmod +x /usr/local/bin/kubectl

# Install Trivy
ARG TRIVY_VERSION=0.77.0

RUN curl -sfL https://raw.githubusercontent.com/aquasecurity/trivy/main/contrib/install.sh \
    | sh -s -- -b /usr/local/bin "v${TRIVY_VERSION}" \
    && trivy --version

USER jenkins
