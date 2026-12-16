# ur-indexer image

The plain cloud indexer is a VM with a persistent disk that runs `ur daemon`. It is DESIGN.md §3.6's VPS, run by the person in their own Google Cloud project or AWS account, and it is not an enclave (DESIGN-COMPUTE.md §11.3, D-ENC-20, D-ENC-22). This directory is its mkosi recipe. The recipe uses Debian 13 on x86-64 from the same signed snapshot and build epoch as the enclave recipe (`snapshot.conf` matches `sidecar/enclave/image/snapshot.conf`, and `build/all`'s contract test holds them equal). It boots in UEFI mode from a unified kernel image with Debian's cloud kernel, which carries gVNIC, ENA and NVMe.

`build.sh <input> <output> <version> <gcp|aws>` runs on a Linux builder with mkosi. The input directory holds three files:

- `ur.deb`: the release's own `ur_<version>_amd64.deb`, the one SHA256SUMS lists. The package carries no unit and no maintainer script.
- `packages.lock`: the complete sorted `dpkg-query -W` list resolved from the pinned snapshot, with `ur` included.
- `artifacts.sha256`: digests of both files.

The script builds the image twice from private copies of those inputs. It installs `ur-indexer-<cloud>.raw` only when the two builds are byte for byte the same. Its finalize step refuses an installed closure that differs from the lock.

The two clouds' images differ only in three things the build enables:

- `ur-daemon@<cloud>.service`
- `ur-data-format@<cloud>.service`
- the time source: Google's metadata server, or the Amazon Time Sync Service

What the image runs:

- `ur-daemon@<cloud>.service` runs `ur daemon --unit --listen 127.0.0.1 --cloud-boot=<cloud>` as the unprivileged system user `ur` (`ur.sysusers`). The daemon listens on loopback alone. It joins `dialout` for the boot line it writes to the serial console. On first start with no state it reads its invite from GCE's metadata server or IMDSv2 user data, enrolls from memory and waits unadmitted (cloud-boot, D-CORE-26, D-TEAM-40).
- `ur-data-format@<cloud>.service` formats the cloud's blank persistent data disk as ext4 labeled `ur-data` on first boot. `var-lib-ur.mount` mounts it at `/var/lib/ur`, the daemon's state, with `nodev,nosuid,noexec`. A disk already labeled `ur-data` is never formatted again. That covers a VM that was stopped and started, and a disk reattached to a newer image (DESIGN-COMPUTE.md §11.11). No blank disk, or more than one, fails the unit, the mount and the daemon, so nothing is formatted by guess.
- systemd-networkd takes DHCP on the one uplink, with systemd-resolved and timesyncd. The cloud's network opens no inbound port (D-ENC-22).
- Getty, serial-getty, console-getty, SSH and cloud-init units are masked. Their generators are off, and every packaged socket unit but the base system's internal ones is masked. No login exists on any console.
- Updates come through Debian's package source and unattended-upgrades, as on any Linux host. `ur` changes only by the wizard's planned move to a newer image, since v0 ships no self-updater (DESIGN.md §4.10, D-ENC-22).

Not yet checked, at M8's entry (STORAGE-814 section 10):

- The disk model strings `ur-data-format` matches are from the clouds' documentation: GCE's `PersistentDisk` on SCSI and `nvme_card-pd` on NVMe, and AWS's `Amazon Elastic Block Store`. They need a check on real instances.
- The image has never been built or booted. Agents cannot fetch mkosi, Debian snapshots or the clouds (QD-025). The owner's pipeline (`../README.md`) runs it.
