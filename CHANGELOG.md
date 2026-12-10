# Changelog

All notable changes to fsledger are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [1.1.0] - 2026-12-10

### Added

- Deduplication repositories (`type: dedupe`) make identical regular files share their extents on btrfs or reflink
  XFS. The catalog's hashes select the candidates, and the kernel compares the bytes under lock (`FIDEDUPERANGE`)
  before sharing them, so contents, timestamps and compared metadata stay as they were. Deduplication needs write
  access to the sources, so it runs in its own daemon, apart from monitoring, with `fsledger-dedupe.service` and
  `examples/dedupe.yaml`. A filesystem with less free space than `dedupe.min_free_percent` (default 10) is left
  unshared, because rewriting a shared extent needs new space.
- Git repositories copy files of 128 KiB or more with `FICLONE` when the storage and the source share a btrfs or
  reflink XFS filesystem, so the mirror uses no extra data blocks. Any clone failure falls back to a plain copy.
- `notifications.ignore_known_files` silences additions and deletions of regular files whose path, SHA256 and mode
  all match a rule. Content and permission changes are still reported, and the inventory and reports are unchanged.
- `fsledger restore` accepts several source paths: each is processed once, and a failing source no longer stops the
  others. `--destination` restores a single source to another absolute path.
- Release builds for x86-64-v2, v3 and v4 and for ARMv8.1, next to the baseline builds. Their `.deb` packages refuse
  to install on a CPU that lacks the level.

### Changed

- The catalogs of one process share a 32 MiB memtable budget instead of a fixed 512 KiB each. A daemon with fewer
  than 32 repositories, and the CLI, write far less while building an inventory.
- Restored files and symbolic links keep the modification time of their snapshot instead of the time of the
  restore, so a later `--overwrite newer` can replace them with a newer recorded version.

### Fixed

- Repositories watching the same root pin it separately: one repository forgetting the root, or accepting a
  filesystem mounted there again, no longer hides a filesystem change from the walk of another.
- After a restart, a repository restores its existing Git HEAD before publishing, so it publishes its history
  without waiting for the startup scan.
- A reconciliation that fails before an incoming synchronization is reported and retried, not only postponed.
- A reconciliation completed for another reason, such as `flush`, satisfies a scheduled one that was waiting for
  pending groups, so the tree is not walked twice.
- The notification debounce window is updated only after its batch is stored: a failed commit no longer delays
  later notifications indefinitely.
- Removing a directory, or replacing it with a file, retires its excluded descendants silently instead of reporting
  them as deleted.
- Incoming synchronization detects a bind mount remounted with a reused mount ID.
- `fsledger verify` forgets retired nested mount points, as the daemon does.
- A file root no longer claims the fanotify events of its siblings, which suppressed their inotify events, for
  example when another source's directory root is moved into place.
- Backdated timestamps are detected only when the file identity is the same.
- A Git mirror retries a symbolic link replaced before its target is read.
- Another message to a Slack webhook can no longer land between the parts of a split message that is slower than
  the per-webhook interval.
- With `reconcile.enabled` off, `fsledger doctor` no longer reports a tree that watches cannot cover as not
  reconciled: the daemon still schedules that reconciliation.
- A single-file `fsledger restore --dry-run` fails when the parent directory of the destination is missing.

### Security

- Built with Go 1.27.5, which fixes vulnerabilities in `encoding/json`, `mime`, `mime/multipart` and `net/http`.

## [1.0.0] - 2026-11-13

First stable release: file integrity monitoring with automatic Git history, actor attribution from fanotify,
`/proc` and Linux Audit, grouped email and Slack alerts, scheduled reports, version comparison and restore.

[1.1.0]: https://github.com/inode64/fsledger/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/inode64/fsledger/releases/tag/v1.0.0
