# The enclave images' builder: Debian 13 with the mkosi that the recipe was built with, for enclave/inputs.sh and
# enclave/build.sh. It is made and used on the build machine alone and is never pushed.
#   docker build -t ur-enclave-builder:local enclave/builder
ARG BASE=debian:trixie@sha256:db311a288aef4e4e0a3c2c1de9a948150774c7a16ac449fc117c899faff8902c
FROM ${BASE}
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        'mkosi=25.3-*' apt binutils ca-certificates cpio cryptsetup-bin debian-archive-keyring dosfstools dpkg-dev dracut-core e2fsprogs \
        fdisk git kmod mtools python3 python3-cryptography python3-pefile reprepro systemd-boot-efi systemd-container systemd-repart \
        systemd-ukify ubuntu-keyring xz-utils zstd \
        bc bison build-essential debhelper flex libelf-dev libssl-dev rsync \
    && rm -rf /var/lib/apt/lists/*
