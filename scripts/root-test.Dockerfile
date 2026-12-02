# Image for scripts/test-root.sh: util-linux (unshare --kill-child, losetup),
# e2fsprogs (runner disks) and btrfs-progs (managed clone images). Built
# locally on first use as runbox-root-test:1.
FROM ubuntu:noble
RUN apt-get update \
 && apt-get install -y --no-install-recommends util-linux mount e2fsprogs btrfs-progs \
 && rm -rf /var/lib/apt/lists/*
