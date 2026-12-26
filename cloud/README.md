# Cloud images and the template

From M8, each signed release publishes what the apps' cloud wizard boots and links. That is the indexer and enclave images in GCP and AWS, and the CloudFormation template a quick-create link names (DESIGN.md §19.11's cloud images and template, D-OPS-25; DESIGN-COMPUTE.md §11.3, §11.5 and D-ENC-22; owner decision 817). Nothing is public before its release is signed. The pipeline builds and imports every image privately. The release's signed `SHA256SUMS` lists `ur-cloud-images.json` and the template. Only `all/ur-cloud-publish.zsh`, after both signatures verify, shares the images and uploads the template.

Agents cannot fetch mkosi, sev-snp-measure, OS snapshots, AWS's firmware or either cloud (QD-025). These scripts are written and contract-tested (`all/cloud_image_contract_test.go`, `manifest/main_test.go`), never run. The owner runs them as below.

## The images

| Image | Built on | Recipe | GCP | AWS |
|---|---|---|---|---|
| enclave | Debian 13 (GCP), Ubuntu 24.04 LTS (AWS) | `sidecar/enclave/image/`, its Ubuntu variant in `ubuntu/`, built twice by `build/enclave/build.sh` | `ur-enclave-<version>` in family `ur-enclave`, with SEV_SNP_CAPABLE, TDX_CAPABLE, UEFI_COMPATIBLE, GVNIC and VIRTIO_SCSI_MULTIQUEUE | `ur-enclave-<version>` in US East (Ohio) and Europe (Ireland), the shared-tenancy SEV-SNP regions, UEFI boot |
| indexer | Debian 13 | `indexer/`, built twice by `indexer/build.sh` | `ur-indexer-<version>` in family `ur-indexer` | `ur-indexer-<version>` in every region the wizard offers indexers in |

In a GCP name the version's dots become hyphens. AWS lists no Debian release for SEV-SNP, so AWS's enclave image is Ubuntu 24.04 built by the same recipe. Debian 13 replaces it there only if AWS lists Debian, or if M8's spike shows Debian booting and attesting on all three families (D-ENC-22).

## Local enclave measurements

Pass the explicit distribution and cloud pair to both builds through the wrapper. A missing cloud argument selects the broker image, which cannot be used here. Keep both cloud variants on hold pending the verified provider mappings, dedicated scratch source, lifetime, approved pricing and actual per-image evidence under QD-2191. The existing independent release checks still apply.

For each distribution, redirect `build/enclave/build.sh` standard output to a separate `enclave-measurements.json`. Diagnostics go to standard error. A successful run reports format 1, the release version, Sidecar commit, distribution, pinned source epoch, the disk's SHA-256 and the guest's verified dm-verity root as `payload_root_sha256`. The wrapper compares the two builds before installing the disk or emitting the report. Keep the report with that exact disk for policy review.

Use the payload root for the matching guest version in the signed enclave policy. The local report alone grants no trust. The signed cloud manifest below carries the AWS launch measurements. Google's signed endorsement covers its firmware. The reference provider is confined to staging.

## The manifest, `ur-cloud-images.json`

`manifest/` writes it (`manifest write`), and the release's sums list it. The apps' `cloud_release.go` (cloud-attest) reads it once the signed sums verify, and it holds the following.

- `format` is 1. A reader refuses any other value. `version` is the release, and `sidecar_commit` is the sidecar commit the images were built from, which run.sh requires to be the release's.
- `images` has four entries in role, then cloud, order: enclave/aws, enclave/gcp, indexer/aws and indexer/gcp. Each has its `os`, the `sha256` of the raw disk both builds produced, and its cloud ids:
  - `gcp`: the project, name, family and guest OS features.
  - `aws_amis`: the region, name and AMI for each region, in region order.
- AWS's enclave image also holds `snp_measurements`, one for each offered shape in `aws-enclave-shapes.txt`, in machine type order. Each has the machine type, the vCPU count, `vmm_type` `ec2`, the 48-byte `measurement` in lowercase hex, the `firmware_sha256` of AWS's firmware, and the measuring `tool` with its digest.
  - On EC2 the launch measurement covers AWS's firmware and the VM's first state alone. The boot volume is not covered, so AWS's enclaves are labeled AP (DESIGN-COMPUTE.md §11.3).
  - GCP's firmware measurements come from Google's signed launch endorsement (QD-1538). The manifest therefore holds no GCP measurement.
- `template` holds the template's release name `ur-cloud-aws-<version>.json`, its `sha256`, and its S3 `bucket`, `region`, `key` (`ur/<version>/<name>`) and virtual-hosted HTTPS `url`. The `url` is what the apps' `CloudAwsSettings.TemplateUrl` names for the release.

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
- **Measurement tool.** sev-snp-measure pinned in `sev-snp-measure.lock` (`version=` and `sha256=` of its source archive, after review). No lock is committed, and none exists until then.
- **AWS firmware.** AWS's firmware built from github.com/aws/uefi at a reviewed commit.
- **Builder.** A Linux builder with mkosi, GNU tar, Python 3 and the gcloud and AWS CLI v2 signed in to the publishing accounts.

The steps, for release `<version>`:

1. Run `all/run.sh` as usual, setting `UR_CLOUD_IMAGES` to an empty directory. It tags the sidecar release commit, builds and uploads ur's artifacts, and stops at the cloud step until that directory holds the manifest.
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
3. Resume `run.sh`. It checks the manifest against the version and the sidecar commit, and `ur-cloud-aws-<version>.json` against the manifest and against `cloud_aws_stack.json` at that commit filled again. It then adds the manifest and the template to SHA256SUMS with ursums' `-also` and uploads both.
4. Publish the release with factury/release's `ur-github` channel. It signs the sums and puts them, with every file they list, on github.com/urnetwork/sidecar/releases.
5. Make the images public at once: until then nobody can start the new release's images. On a machine signed in to both clouds, run
   `ur release fetch <directory> ur-cloud-images.json ur-cloud-aws-<version>.json`, then `all/ur-cloud-publish.zsh <version> <directory>`.
   1. `ur release verify` checks both of the release's signatures, and that both files are the signed ones.
   2. The scripts check every GCP image's description and every AMI's `ur:sha256` tag against the manifest, each region's block public access, and the template's S3 key, before anything changes.
   3. They grant `roles/compute.imageUser` to `allAuthenticatedUsers` on each GCP image and `launchPermission` group `all` on each AMI. They upload the template with `If-None-Match: *`, never over another object.

   Every act can be repeated: after a failure part way, run the same command again. The apps read the manifest from the release itself.
6. The two compute-policy holders take the manifest's SEV-SNP measurements into the signed policy as `reproduced` profiles (DESIGN-COMPUTE.md §5.4).

## Checks against sidecar

Three tests hold this pipeline to the sidecar commit beside build. Each reads that sibling checkout and skips without it.

- `all/cloud_image_contract_test.go`'s `TestCloudImageReleaseTemplateIsSidecarsWithItsAmis` fills cloud-aws's real `cloud_aws_stack.json`. It requires that only the image mapping changed, that the template's rules allow enclave stacks exactly where the enclave AMI is, that its launch template reads only the two roles, and that every machine type it allows is one `aws-enclave-shapes.txt` measures.
- `TestCloudImageManifestIsTheDevicesFixture` holds sidecar's device fixture to this tool's output (above).
- sidecar's `cli/cloud_boot_indexer_unit_test.go` parses `indexer/ur-daemon@.service`'s ExecStart under ur daemon's own usage and runs cloud-boot's checks on it for both clouds.

## Not built yet

- **The enclave measurement manifest (ENC-M14-17, track enc-m14-08).** `enclave-measurements.json` with GCP's image-dependent registers and the payload root hash isn't built. That work belongs to enc-m14-08.
- **The AWS price table.** The table each release publishes for the wizard's estimate (QD-1541) is cloud-aws's and not part of this pipeline yet.
