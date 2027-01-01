# Test image for install.sh on Ubuntu: nothing of Stackstead is baked in.
FROM ubuntu:24.04@sha256:541f4bc68ba6724c7bbf055e3f8e9fd1be134f690a5521a22e7904249ed82f09
LABEL stackstead.test="image"
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      curl ca-certificates openssh-client tar systemd procps util-linux passwd \
 && rm -rf /var/lib/apt/lists/*
