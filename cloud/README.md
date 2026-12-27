# Cloud images and the template

Each signed release publishes what the apps' cloud wizard boots and links. That is the indexer and enclave images in GCP and AWS, and the two CloudFormation templates that quick-create links name (DESIGN.md §19.11's cloud images and template, D-OPS-25; DESIGN-COMPUTE.md §11.3, §11.5 and D-ENC-22; owner decision 817). Nothing is public before its release is signed. The pipeline builds and imports every image privately. The release's signed `SHA256SUMS` lists four files:

| File | What it is | Made by |
|---|---|---|
| `ur-cloud-images.json` | every image, by its digest and its ids in both clouds, and AWS's launch measurements | `manifest write` |
| `ur-cloud-aws-<version>.json` | the template of a new stack | `manifest write`, from sidecar's `cloud_aws_stack.json` |
| `ur-cloud-aws-device-<version>.json` | the template that lets another device of the person's into their stack | a copy of sidecar's `cloud_aws_device.json` |
| `enclave-measurements.json` | what the enclave image measures to on each machine type at Google | `gcpmeasure rows` |

A release without all four doesn't exist: `all/run.sh` refuses it (`release-check.zsh`), before the builds where the values or the prices are missing, and before the sums where a file is. Only `all/ur-cloud-publish.zsh`, after both signatures verify, shares the images and uploads the templates.

Agents cannot fetch mkosi, sev-snp-measure, OS snapshots, AWS's firmware or either cloud (QD-025). These scripts are written and contract-tested against stand-ins (`all/cloud_image_contract_test.go`, `all/cloud_own_test.go`, `manifest/`, `gcpmeasure/`, `awsprices/`), never run in a real account. The owner runs them as below.

## What a release's own cloud names

sidecar's `cloud_release_values.json` is the only place. It is empty until the owner fills it, and `run.sh` refuses to start with an empty value.

| Value | What it is |
|---|---|
| `google_client_id`, `google_client_secret` | the Google sign-in client of the apps and `ur` (kind "Desktop app"). Google calls that secret no secret: it is in every app |
| `google_browser_client_id` | ur.io's client (kind "Web application") |
| `google_image_project` | the publishing project that holds the images |
| `aws_template_bucket`, `aws_template_region` | the public bucket that holds the templates, and its region |

## Prices

The app shows the whole price before anything is made: the machine, the data disk, the machine's own disks (20 GiB, and 32 GiB of scratch for a sealed computer) and its public address.

- **AWS** tells prices to nobody who isn't signed in, so sidecar carries `cloud_aws_prices.json` with the day AWS gave them, which the app says. `awsprices write <file>` reads AWS's public price files and writes the table new; commit it to sidecar. `run.sh` refuses a table older than 35 days.
- **Google** tells them with the person's own sign-in. One price is a constant, the public address: `PriceAddressNanoUsdPerHour` in sidecar's `cloud_gcp.go`, 0.005 US dollars an hour, from cloud.google.com/vpc/network-pricing on 2026-12-27. Look at that page when the AWS table is written new.

## The images

| Image | Built on | Recipe | GCP | AWS |
|---|---|---|---|---|
| enclave | Debian 13 (GCP), Ubuntu 24.04 LTS (AWS) | `sidecar/enclave/image/`, its Ubuntu variant in `ubuntu/`, built twice by `build/enclave/build.sh` | `ur-enclave-<version>` in family `ur-enclave`, with SEV_SNP_CAPABLE, TDX_CAPABLE, UEFI_COMPATIBLE, GVNIC and VIRTIO_SCSI_MULTIQUEUE | `ur-enclave-<version>` in US East (Ohio) and Europe (Ireland), the shared-tenancy SEV-SNP regions, UEFI boot |
| indexer | Debian 13 | `indexer/`, built twice by `indexer/build.sh` | `ur-indexer-<version>` in family `ur-indexer` | `ur-indexer-<version>` in every region the wizard offers indexers in |

In a GCP name the version's dots become hyphens. AWS lists no Debian release for SEV-SNP, so AWS's enclave image is Ubuntu 24.04 built by the same recipe. Debian 13 replaces it there only if AWS lists Debian, or if M8's spike shows Debian booting and attesting on all three families (D-ENC-22).

## What the enclave images measure to

Pass the explicit distribution and cloud pair to both builds through the wrapper. A missing cloud argument selects the broker's image, which cannot be used here.

For each distribution, redirect `build/enclave/build.sh` standard output to a separate `enclave-build.json`. Diagnostics go to standard error. A successful run reports format 1, the release version, Sidecar commit, distribution, pinned source epoch, the disk's SHA-256 and the guest's verified dm-verity root as `payload_root_sha256`. The wrapper compares the two builds before installing the disk or emitting the report. Keep the report with that exact disk. It alone grants no trust.

- **AWS (SEV-SNP).** The launch measurement covers AWS's firmware alone. `measure.zsh` computes it for each shape, and the manifest carries it.
- **Google (SEV-SNP and TDX).** The firmware is covered by Google's signed launch endorsement. What it boots is in the vTPM's PCR 4, 9, 11 and 15, or in TDX's RTMR 0 to 3. `gcpmeasure` computes from the raw disk what can be computed. The order of the firmware's own events only a machine at Google shows, so `record-boot.zsh` starts the private image once on each type of `gcp-enclave-shapes.txt` and keeps its record. `gcpmeasure rows` writes a row only where the record's registers follow from the image itself. So nothing is trusted because a machine said it.
- **The signed list.** `gcpmeasure profiles` prints the same registers as a change set for `sidecarctl compute policy build`, and `--cloud-endorsement` gives that command Google's endorsement of the firmware, read from the bucket that Google publishes it in. A device admits a machine only where the release's row and the list's profile say the same.

## The manifest, `ur-cloud-images.json`

`manifest/` writes it (`manifest write`), and the release's sums list it. The apps' `cloud_release.go` (cloud-attest) reads it once the signed sums verify, and it holds the following.

- `format` is 1. A reader refuses any other value. `version` is the release, and `sidecar_commit` is the sidecar commit the images were built from, which run.sh requires to be the release's.
- `images` has four entries in role, then cloud, order: enclave/aws, enclave/gcp, indexer/aws and indexer/gcp. Each has its `os`, the `sha256` of the raw disk both builds produced, and its cloud ids:
  - `gcp`: the project, name, family and guest OS features.
  - `aws_amis`: the region, name and AMI for each region, in region order.
- AWS's enclave image also holds `snp_measurements`, one for each offered shape in `aws-enclave-shapes.txt`, in machine type order. Each has the machine type, the vCPU count, `vmm_type` `ec2`, the 48-byte `measurement` in lowercase hex, the `firmware_sha256` of AWS's firmware, and the measuring `tool` with its digest.
  - On EC2 the launch measurement covers AWS's firmware and the VM's first state alone. The boot volume is not covered, so AWS's enclaves are labeled AP (DESIGN-COMPUTE.md §11.3).
  - GCP's firmware measurements come from Google's signed launch endorsement (QD-1538), and those of the boot are in `enclave-measurements.json`. The manifest holds no GCP measurement.
- `template` holds the first template's release name `ur-cloud-aws-<version>.json`, its `sha256`, and its S3 `bucket`, `region`, `key` (`ur/<version>/<name>`) and virtual-hosted HTTPS `url`. The `url` is what the apps' `CloudAwsSettings.TemplateUrl` names for the release.

The file has one canonical form: two-space indented JSON and a final newline, as `manifest write` emits it. `manifest check` and `manifest rows` refuse any other bytes, any unknown field and any rule `write` would refuse. A device admits a cloud enclave's measurement only when the signed sums, through this file, and the signed policy both hold it (FS-145, FI-35).

sidecar's `testdata/cloud/release/ur-cloud-images.json` is this tool's output for fixed inputs, and the device's tests (`cloud_images_release_test.go`) read it through `cloud_release.go`. `all/cloud_image_contract_test.go`'s `TestCloudImageManifestIsTheDevicesFixture` writes it again and requires the same bytes, so a format change here fails until that fixture is regenerated (its README says how).

## The release template, `ur-cloud-aws-<version>.json`

sidecar's `cloud_aws_stack.json`, which the apps embed, names no image: its `Images` mapping holds one placeholder row, `unpublished`, and no region, so a stack made from it fails at its launch template (cloud-aws). `manifest write -template-source` fills that mapping with the release's AMIs and writes the result beside the manifest. Each region the release publishes an AMI in gets a row naming the `indexer` and `enclave` AMI there, and `unpublished` for a role it has none of there. The template's rules keep enclave stacks to the two SEV-SNP regions, and a row naming both roles keeps every `Fn::FindInMap` defined. Every other byte of the source is kept, so the release copy differs from the commit's template in that mapping alone. `manifest check -template-source` fills the commit's source again and requires the release copy's exact bytes.

## The owner's run

Prerequisites, all the owner's (§23.7; STORAGE-814 section 10's owner steps):

- **Release keys.** The release key ceremony (EXT-3), so the sums can be signed.
- **GCP.** URnetwork's GCP publishing project and a staging bucket in it.
- **AWS.** An account with:
  - an import bucket and the `vmimport` service role in the home region;
  - a public template bucket, whose policy lets anyone read `ur/*`;
  - AMI block public access off in every offered region.
- **Google sign-in clients.** The two of `cloud_release_values.json`, on a consent screen that Google has verified.
- **Measurement tool.** sev-snp-measure pinned in `sev-snp-measure.lock` (`version=` and `sha256=` of its source archive, after review). No lock is committed, and none exists until then.
- **AWS firmware.** AWS's firmware built from github.com/aws/uefi at a reviewed commit.
- **Builder.** A Linux builder with mkosi, GNU tar, Python 3 and the gcloud and AWS CLI v2 signed in to the publishing accounts.

The steps, for release `<version>`:

0. Before the release, in sidecar: `cloud_release_values.json` has its six values, and `cloud_aws_prices.json` is at most 35 days old (`awsprices write`). `release-check.zsh source <sidecar>` says so.
1. Run `all/run.sh` as usual, setting `UR_CLOUD_IMAGES` to an empty directory. Without it `run.sh` refuses to start. It tags the sidecar release commit, builds and uploads ur's artifacts, and stops at the cloud step until that directory holds the four files.
2. On the Linux builder, from that tagged commit and the uploaded `ur_<version>_amd64.deb`:
   1. Prepare the enclave images' inputs, once for each distribution, and build the images twice each:
      - `docker build -t ur-enclave-builder:local enclave/builder`, the builder, which stays on this machine;
      - `enclave/inputs.sh <sidecar> <kernel> <cache> <inputs> debian`, and then `ubuntu`. `<sidecar>` is a checkout of the release commit, which has the recipe in its version folder. `<kernel>` is a folder with the newest `linux-source-6.12` and `linux-config-6.12` packages of trixie-security, or the `linux-image-ur-enclave.deb` of the first run;
      - `build/enclave/build.sh` with final arguments `debian cloud:gcp` for GCP's Debian 13 image
      - the same script with final arguments `ubuntu cloud:aws` for AWS's image.
      - `<sidecar>/v2026/enclave/image/room-test.sh <image> <linux-image-ur-enclave.deb> <test program>` for each of the two, on a machine with `/dev/kvm`. The program is `CGO_ENABLED=0 go test -c -tags ur_enclave .`, made in `<sidecar>/v2026`. No other check starts the agents' container on the image's own kernel. Go on only if it passes.
   2. Build the indexer images, `indexer/build.sh <in> <out> <version> gcp`, and then `aws`.
   3. Measure AWS's shapes: `measure.zsh <AWS firmware> aws-enclave-shapes.txt measurements.tsv`.
   4. Import privately, appending each command's rows to `gcp.tsv` or `aws.tsv`:
      - `gcp-publish.zsh import enclave|indexer <version> <raw disk>`;
      - `aws-publish.zsh import enclave <version> <raw disk> us-east-2 eu-west-1`;
      - `aws-publish.zsh import indexer <version> <raw disk> <home region> <offered regions...>`.
   5. Write the manifest and the release template: `manifest write -version <version> -sidecar-commit <commit> -o $UR_CLOUD_IMAGES -image enclave/aws=… -image enclave/gcp=… -image indexer/aws=… -image indexer/gcp=… -gcp gcp.tsv -aws aws.tsv -measurements measurements.tsv -aws-enclave-shapes aws-enclave-shapes.txt -aws-indexer-regions <offered regions> -template-source <sidecar>/cloud_aws_stack.json -template-bucket <bucket> -template-region <region>`. The offered regions are those sidecar's `DefaultCloudSettings` runs the indexer kind in on AWS (US East (Ohio) and Europe (Ireland) today).
   6. Copy the second template: `cp <sidecar>/v2026/cloud_aws_device.json $UR_CLOUD_IMAGES/ur-cloud-aws-device-<version>.json`.
   7. Record a boot of the private enclave image on each machine type at Google: `record-boot.zsh <version> <roothash file> gcp-enclave-shapes.txt <boots>`. It costs less than 1 US dollar, says so, asks first, and deletes every machine and disk, also after a failure.
   8. Write what the image measures to: `gcpmeasure rows -version <version> -sidecar-commit <commit> -payload-root <payload_root_sha256> -image-sha256 <digest of the GCP disk> -shapes gcp-enclave-shapes.txt -boots <boots> -certificates <Google's vTPM certificates> -o $UR_CLOUD_IMAGES <GCP disk>`. It refuses a boot that doesn't follow from the disk.
3. Resume `run.sh`. It holds the four files to the version, to the sidecar commit and to `cloud_release_values.json`, fills `cloud_aws_stack.json` at that commit again and compares it with `ur-cloud-aws-<version>.json`. It then adds the four to SHA256SUMS with ursums' `-also` and uploads them.
4. Publish the release with factury/release's `ur-github` channel. It signs the sums and puts them, with every file they list, on github.com/urnetwork/sidecar/releases.
5. Make the images public at once: until then nobody can start the new release's images. On a machine signed in to both clouds, run
   `ur release fetch <directory> ur-cloud-images.json ur-cloud-aws-<version>.json ur-cloud-aws-device-<version>.json enclave-measurements.json`, then `all/ur-cloud-publish.zsh <version> <directory>`.
   1. `ur release verify` checks both of the release's signatures, and that the four files are the signed ones.
   2. The scripts check every GCP image's description and every AMI's `ur:sha256` tag against the manifest, the enclave image's Secure Boot list, each region's block public access, and both templates' S3 keys, before anything changes.
   3. They grant `roles/compute.imageUser` to `allAuthenticatedUsers` on each GCP image and `launchPermission` group `all` on each AMI. They upload the templates with `If-None-Match: *`, never over another object.

   Every act can be repeated: after a failure part way, run the same command again. The apps read the manifest from the release itself.
6. The two compute-policy holders take AWS's measurements from the manifest and Google's from `gcpmeasure profiles`, with Google's endorsement, into the signed list as `reproduced` profiles (DESIGN-COMPUTE.md §5.4). An app starts the image of the version that this list pins, not simply the newest one. So until this step the apps go on with the release that the list pins already, and in the first release no sealed computer is offered.
7. Prove it once in each cloud, on an account of your own: `prove-own-cloud.zsh gcp <answers>`, then `aws`. It makes a sealed computer with `ur cloud new`, stops it, starts it, deletes it and asks the cloud whether anything is left, for less than 0.20 US dollars each. The answers file has a yes or a no for each question.

## Checks against sidecar

Three tests hold this pipeline to the sidecar commit beside build. Each reads that sibling checkout and skips without it.

- `all/cloud_image_contract_test.go`'s `TestCloudImageReleaseTemplateIsSidecarsWithItsAmis` fills cloud-aws's real `cloud_aws_stack.json`. It requires that only the image mapping changed, that the template's rules allow enclave stacks exactly where the enclave AMI is, that its launch template reads only the two roles, and that every machine type it allows is one `aws-enclave-shapes.txt` measures.
- `TestCloudImageManifestIsTheDevicesFixture` holds sidecar's device fixture to this tool's output (above).
- sidecar's `cli/cloud_boot_indexer_unit_test.go` parses `indexer/ur-daemon@.service`'s ExecStart under ur daemon's own usage and runs cloud-boot's checks on it for both clouds.
