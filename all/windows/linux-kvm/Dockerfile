# QEMU, UEFI firmware and the disk-image tools of linux-kvm.sh, so the Linux host installs nothing.
FROM debian:trixie-slim
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends qemu-system-x86 qemu-utils ovmf xorriso 7zip wimtools \
 && rm -rf /var/lib/apt/lists/*
