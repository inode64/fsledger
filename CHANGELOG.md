# Changelog

All notable changes to fsledger are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

Changes in behavior:

- `fsledger restore` refuses an empty `--destination` instead of restoring over the original path, removes its
  temporary file when interrupted, and says that permissions other than the executable bit are not restored.
- `storage.git.timeout` no longer limits `fsledger restore`, which failed on trees that take longer to write.
- Scans, status snapshots and restores of large trees use less CPU and memory.
- `fsledger check --recipients` asks the mail server of each email notifier whether it accepts the configured
  addresses, without sending anything.
- `fsledger status` warns about a recipient that the mail server refuses from the first failure, instead of when the
  retries end, about a day later, and counts those notifications in `catalog.rejected_notifications`.
- `fsledger metrics` writes the state of every repository in Prometheus text format, from the snapshots that
  `status` shows.
- `fsledger mcp --client NAME` lets an MCP client read the status, the sources, the history of changes and, with the
  level `backup`, the resolved configuration. It changes nothing and serves only the clients of `mcp.yaml`.
- `/usr/share/mcp-programs/fsledger.yml` tells other programs how to start the MCP server and read the metrics.
- With `storage.git.bidirectional`, the log warns once when diverged histories or another conflict stop the
  synchronization, and says when it ends. A divergence was only visible in `sync_conflict` of `fsledger status`.
- The log also warns when fetching the Git remote begins to fail, once per streak of failures, and says when it
  recovers. That was only visible in `last_fetch_error`.
- `timeout` of an AI profile can be up to 20 seconds, for models that take longer than the previous maximum of 5,
  which is still the default. The commit and its alert wait for the summary.
- Bash completes the commands of `fsledger`, their options and the names of the repositories. `make install` and the
  packages install the script, which `fsledger completion bash` also prints.

Fixes:

- Replacing the directory that holds a source, or mounting again the filesystem that holds it, no longer leaves the
  new source unwatched. A directory that takes long to return is looked for every 30 seconds.
- A directory moved and deleted at once is no longer reported as lost inotify coverage (`invalid argument`).
- A file or directory whose parent becomes a file or a symbolic link before it is read no longer raises an error
  alert (`open source parent: … not a directory`, `too many levels of symbolic links`) and a complete reconciliation
  without actors. Neither does it count as lost inotify coverage.
- inotify watches a source again after a file took the place of a directory above it for a while. The repository
  stayed on scheduled scans until the daemon was restarted.
- AI summaries work with the models that reason before answering, such as Claude Opus 5 and later. Their answer was
  discarded and the commit kept its usual message.
- Events still queued when a scheduled reconciliation or an incoming change begins keep their user and process.
- A path written by several processes stays without an actor even if other events follow, and no longer prevents
  Audit from identifying the writer of unrelated paths.
- The Git mirror keeps its copy of a file that disappears for a moment while it is being copied.
- An exclusion whose alternatives are absolute, such as `{/srv/a,/srv/b}/cache`, takes effect. It was accepted but never
  matched, so review what such a pattern was meant to keep out of the Git history.
- One unreadable directory below a source pattern no longer drops the sources that the pattern matches elsewhere.
- Queued alerts keep names that are not valid UTF-8: `Paths`, in templates, replaced their invalid bytes.
- An incoming synchronization interrupted by a reboot is resumed instead of being reported as a conflict.
- Stopping the daemon no longer reports a failed fetch or push, nor fails because a source has just been deleted.
- `fsledger restore` reports a damaged repository as such, not as a missing path, and finds the history of a mirrored
  file named `HEAD`.
- An email refused because of one recipient names that cause.
- A source that is still skipped, for example for lack of permission, is no longer announced as recovered, and its
  warning stays in `fsledger status`.
- `fsledger dedupe` no longer stops because one file keeps changing: it lists such files in `unstable_paths`.
- `fsledger verify` also lists them and shows the changes that it recorded in the other files. It ended as failed and
  showed nothing, and the next run no longer found those changes.
- Duplicates on different subvolumes of a btrfs filesystem low on space count as `low_space`.
- Schedules keep every existing local time on the days when a clock change skips midnight or lasts half an hour.
- An AI summary whose last provider times out reports `timeout`.
- Several mounts on one directory are watched once.
- Fetch intervals and backoff count from the end of the previous attempt, and only the exact remote branch is
  fetched.
- A repository that failed to start refreshes its sources before it is retried.
- A long Slack message is split between lines. Cutting it every 12,000 characters could leave a path in two messages.
- A message that a program other than the kernel sends to the Audit socket no longer ends the attribution by Audit
  until the daemon is restarted.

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

[Unreleased]: https://github.com/inode64/fsledger/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/inode64/fsledger/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/inode64/fsledger/releases/tag/v1.0.0
