# VM install test

Boots a disposable Debian 13 cloud VM with QEMU/KVM and cloud-init, then runs the real
installer with systemd and Docker inside the guest.

## What it verifies

- Fresh install on Debian 13 with `--caddy-profile internal`
- systemd units active and enabled
- HTTPS control plane and app routing through Caddy
- Token login, secret injection as file and environment variable
- `up` idempotency (`Unchanged`)
- In-place upgrade: release switch, state preservation, container not restarted
- Failed upgrade rollback to the previous release, state restore, failed release cleanup
- Uninstall and purge

## Requirements

- Linux x86_64 with `/dev/kvm` (or `HARDVOXEL_VM_ACCEL=tcg`, much slower)
- `qemu-system-x86_64`, `qemu-img`, `mkfs.vfat`, `mcopy`, `curl`, `ssh`, `ss`
- On Fedora:

```bash
sudo dnf install -y qemu-kvm qemu-img dosfstools mtools
```

## Run

```bash
make vm
```

Or directly:

```bash
test/vm/run.sh
```

The Debian 13 genericcloud image is cached in `~/.cache/hardvoxel-vm`. Add
`--keep` to leave the VM running and print its SSH command.

## Notes

- DNS uses `/etc/hosts` and Caddy's internal CA; this does not test public DNS or Let's Encrypt.
- The VM uses user-mode networking; the test SSH port is forwarded to localhost.
- The guest installs `docker.io` from Debian repositories on first boot.
