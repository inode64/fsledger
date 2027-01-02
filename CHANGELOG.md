# Changelog

All notable changes to fsledger are documented in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Fixed since 1.2.0

- On Linux 6.9 or later, a program that exits right after writing a file, such as `tar`, `cp` or `sed -i`, no longer
  counts as a second, unknown writer of it. The change lost its user and process, often with the reason
  `conflicting actors`, although fsledger had identified the program in an earlier event.
- A short command that exits while fsledger reads its details from `/proc` keeps its user, and its program if that had
  been read. Everything was discarded and the change had no actor.
- A command that lives for microseconds, such as `chmod` or a small `cp`, is identified as soon as its event is read,
  and for as long as its PID is still its own. Most of them left changes without user or process. The time left is
  shortest on Linux older than 6.13, and older than 6.9 such a command often stays unknown.
- A change by a command that exited before its executable was read shows the short name of the process, such as `chmod`,
  in the summary and as `name:`. It said only `process modified files`.
- Deleting a directory tree, as `rm -r` or the update of a plugin does, keeps the user and process of the program. Its
  files were deleted before fsledger could name their directory, which gave `conflicting actors` almost every time.
- Creating a directory tree, as `cp -r` or the installation of a plugin does, keeps the user and process of the program.
  Files created before fsledger had marked their new directory gave `conflicting actors` in most cases.
- After a source directory itself is replaced, as a deployment that swaps the root of a website does, changes in the new
  directory keep their user and process. They lacked both for up to 30 seconds. The replacement also names its program,
  unless it exits at once, as `mv` does.

## [1.2.0] - 2027-01-01

### Added in 1.2.0

- `fsledger check --recipients` asks the mail server of each email notifier whether it accepts the configured
  addresses, without sending anything.
- `fsledger metrics` writes the state of every repository in Prometheus text format, from the snapshots that
  `status` shows.
- `fsledger mcp --client NAME` lets an MCP client read the status, the sources, the history of changes and, with the
  level `backup`, the resolved configuration. It changes nothing and serves only the clients of `mcp.yaml`.
- `/usr/share/mcp-programs/fsledger.yml` tells other programs how to start the MCP server and read the metrics.
- Bash completes the commands of `fsledger`, their options and the names of the repositories. `make install` and the
  packages install the script, which `fsledger completion bash` also prints.
- `notifications.suspicious.use` names who is told when an added or rewritten PHP file, image, `.htaccess`, `.user.ini`
  or `php.ini` looks like malicious code, with the reason and the line. `notifications.ignore` does not silence these
  alerts and `debounce` does not hold them. It is off by default.

### Changed in 1.2.0

- If the first Git push after startup fails, fsledger retries a URL or named remote after 10 seconds
  or `push_interval`, whichever is shorter. This lets publication resume sooner when the network comes
  up after the daemon. The warning shows the time until the next attempt.
- `notifications.ignore_known_files` now requires a match on the file's own path. A match on a parent
  directory alone used to silence alerts for nested files with the same SHA256 and mode. Use a trailing
  slash or `/**` to select the entire directory tree.
- A known birth time of zero now appears as the Unix epoch in alerts and counts when checking whether
  a file's modification time predates its creation by more than one hour.
- Routine scans that find no changes log their start and completion at debug level. The status and metrics
  still record every scan. Startup, retries, full scans, changes and unstable paths remain visible at info level.
- `fsledger restore` refuses an empty `--destination` instead of restoring over the original path, removes its
  temporary file when interrupted, and says that permissions other than the executable bit are not restored.
- `storage.git.timeout` no longer limits `fsledger restore`, which failed on trees that take longer to write.
- Scans, status snapshots and restores of large trees use less CPU and memory.
- `fsledger status` warns about a recipient that the mail server refuses from the first failure, instead of when the
  retries end, about a day later, and counts those notifications in `catalog.rejected_notifications`.
- With `storage.git.bidirectional`, the log warns once when diverged histories or another conflict stop the
  synchronization, and says when it ends. A divergence was only visible in `sync_conflict` of `fsledger status`.
- The log also warns when fetching the Git remote begins to fail, once per streak of failures, and says when it
  recovers. That was only visible in `last_fetch_error`.
- `timeout` of an AI profile can be up to 20 seconds, for models that take longer than the previous maximum of 5,
  which is still the default. The commit and its alert wait for the summary.
- `make install-systemd` and `make install-openrc` install only the service files. A first installation runs
  `make install` before. They installed everything, so updating a unit also put back the example profiles that the
  administrator had deleted, and the daemon loaded them.
- AI summaries of commits and reports never include `.env`, `wp-config.php` or their copies, such as `.env.local` and
  `wp-config.php.bak`, even if `ia_include` or `reports.ai.include` selects them. A broad pattern used to send them.

### Fixed in 1.2.0

- Events delivered out of order no longer shorten the quiet interval before a commit or delay the start of
  the `commit.max_delay` timer.
- `fsledger status` no longer marks the count of missed scans as approximate when the daemon reached its
  counting limit and had counted every missed scan.
- Suspicious file alerts now recognize tabs in Apache directives and line breaks in nested PHP calls.
  An empty PHP setting followed by a comment or a different setting with a similar name no longer triggers an alert.
- A file that a program rewrites in several steps every minute is no longer committed halfway through whenever
  `commit.max_delay` expires during the rewrite. Such a commit was followed by another that undid it.
- `restore --date` and MCP `history` reject local times skipped by a clock change. Such a time
  could silently select a commit from a different hour or day.
- MCP `history` rejects `0001-01-01T00:00:00Z` like other dates before the Unix epoch. It used to
  return the latest commits as if the date had been omitted.
- After a clock rollback, `status`, `metrics` and MCP report a repository as stopped if its last
  heartbeat is more than five seconds in the future. If only the content is that far ahead, they
  report a warning and keep the recorded running state.
- Deduplication stops on cancellation and reports an interrupted pass even when low space or previously
  shared files leave no blocks to share.
- `restore --date` and MCP `history` now include the last second of a local date across midnight clock
  changes. They reject dates skipped entirely by the server's time zone.
- MCP `history` rejects an explicit `limit` of zero. Omitting it still requests up to 20 commits.
- The daemon waits at least one second between the last part of a Slack message and the next post to the same
  webhook, even when saving delivery progress takes longer than a second.
- AI summaries reject HTTP response bodies over 64 KiB even when the first JSON value fits within the limit.
- Replacing the directory that holds a source, or one further above it, or mounting again the filesystem that holds it,
  no longer leaves the new source unwatched. A directory that takes long to return is looked for every 30 seconds.
- A directory moved and deleted at once is no longer reported as lost inotify coverage (`invalid argument`).
- A file or directory whose parent becomes a file or a symbolic link before it is read no longer raises an error
  alert (`open source parent: … not a directory`, `too many levels of symbolic links`) and a complete reconciliation
  without actors. Neither does it count as lost inotify or fanotify coverage.
- A directory moved out of another one that is deleted at once, as many updates do, is no longer reported as lost
  fanotify coverage, and the change keeps its user and process.
- Audit identifies the writer of a change also when its rules exclude the process title, when SELinux, AppArmor or IMA
  add a record to the event, when the file was opened with `openat2` and when the directory of a deleted file has been
  replaced.
- On ext4, a directory whose inode number is being given to a new file is no longer reported, at times, as lost
  fanotify coverage (`cannot allocate memory`).
- inotify watches a source again after a file took the place of a directory above it for a while. The repository
  stayed on scheduled scans until the daemon was restarted.
- inotify watches a source again when the walk that follows a loss of events fails, for example with an input/output
  error. That walk was not repeated, and the repository stayed on scheduled scans.
- What changes in a directory created while inotify loses events is recorded as soon as the directory is watched, not at
  the next scheduled scan.
- AI summaries work with the models that reason before answering, such as Claude Opus 5 and later. Their answer was
  discarded and the commit kept its usual message.
- Events still queued when a scheduled reconciliation or an incoming change begins keep their user and process.
- Removing a nested directory tree no longer commits every pending change at once, before `commit.debounce`, nor starts
  one complete reconciliation after another while the removal lasts.
- A path written by several processes stays without an actor even if other events follow, and no longer prevents
  Audit from identifying the writer of unrelated paths.
- The Git mirror keeps its copy of a file that disappears for a moment while it is being copied.
- Copying a source to the Git mirror no longer advances its access time.
- A directory whose name is not valid UTF-8 no longer stops the commits of its repository, nor does a source that Git
  refuses for its own name, such as `git~1`, or a name too long for the filesystem of the mirror. The last two are left
  out of the mirror.
- A file named `.git` followed by U+FFFE or U+FFFF is left out of the mirror, like the other aliases of `.git`. A remote
  that checks the objects refused every push.
- A filesystem hidden by a later mount no longer counts as mounted: its files were recorded as deleted.
- A FUSE filesystem that answers an interrupted request with `EINTR` no longer makes the scan fail.
- The error of a file or directory that cannot be read says which one it is.
- An exclusion whose alternatives are absolute, such as `{/srv/a,/srv/b}/cache`, takes effect. It was accepted but never
  matched, so review what such a pattern was meant to keep out of the Git history.
- One unreadable directory below a source pattern no longer drops the sources that the pattern matches elsewhere.
- Queued alerts keep names that are not valid UTF-8: `Paths`, in templates, and the reasons of errors and recoveries
  replaced their invalid bytes.
- An incoming synchronization interrupted by a reboot is resumed instead of being reported as a conflict.
- An incoming change whose name is too long for the filesystem of the sources is a conflict. Its application was
  repeated for good, and nothing else of the repository was recorded meanwhile.
- Disabling `storage.git.bidirectional` ends a conflict of the synchronization. `sync_conflict` kept it for good, and
  the log warned about it at every start.
- After the local version of a conflicting incoming change is committed, `sync_conflict` and the log no longer alternate
  between that conflict and the resulting divergence at every reconciliation and fetch.
- Stopping the daemon no longer reports a failed fetch or push, nor fails because a source has just been deleted.
- A stop requested while the daemon still starts to watch its sources no longer begins a complete reconciliation first.
- `fsledger restore` reports a damaged repository as such, not as a missing path or an empty history, finds the history
  of a mirrored file named `HEAD`, and escapes the control characters of the names that it prints.
- A Git command ended by `storage.git.timeout`, by a stop or by the kernel no longer leaves unfinished objects and packs
  in the mirror, one more with every retry. One killed from outside, for example when memory runs out, no longer blocks
  the repository until the daemon is restarted.
- A commit that Git had recorded when its time limit ended is published. It waited for the next change.
- A mirror that loses its `.git` directory is reported. If its parent directories belonged to another repository, the
  commits went there.
- An email that cannot be delivered says why: the recipient or the step that the mail server refused, with its code, a
  timeout, or a server that does not offer PLAIN authentication.
- A mail server that takes more than 15 seconds to accept a message, for example because it scans it, no longer gets it
  again and again. It now has two minutes, which a stop of the daemon also waits for.
- A line break in a file name no longer stops an alert whose template shows the path or the reason in its subject.
- A configuration file that uses `${HOST}` no longer fails to load because of where its comments are, and its errors
  name the right line.
- `fsledger check` says why and on which line a template does not parse, names an empty file as such, and refuses a Git
  remote without a host name, such as `ssh://:22/repo`, to which every push failed.
- A source that is still skipped, for example for lack of permission, is no longer announced as recovered, and its
  warning stays in `fsledger status`.
- An incoming change that waits for a deferred or unstable path is logged once for each reason, not at every fetch.
- Making one of several skipped sources readable no longer sends another error alert, which named that source too.
- With 16 or more skipped sources, the status and the alerts of a later error give its reason, and its recovery is
  announced.
- The warning about a filesystem without the attributes that `integrity` compares goes when its source does.
- A `fsledger flush` repeated while the first one is still being served is served too.
- The error about a repository in use names `fsledger dedupe` too, which also locks it.
- A file that never stops changing no longer keeps an error of its repository open. The recovery was never sent, and
  later errors raised no alert until the daemon was restarted.
- `fsledger dedupe` no longer stops because one file keeps changing: it lists such files in `unstable_paths`.
- `fsledger verify` also lists them and shows the changes that it recorded in the other files. It ended as failed and
  showed nothing, and the next run no longer found those changes.
- Duplicates on different subvolumes of a btrfs filesystem low on space count as `low_space`.
- Schedules keep every existing local time on the days when a clock change skips midnight or lasts half an hour.
- Changes found by a scheduled scan or a `flush` no longer give `overflow or retry` as their reason in commits, alerts
  and reports.
- Git commits mention accumulated changes only when `commit.defer` had held some back. With `commit.defer` or AI
  summaries, every reconciliation claimed them, and the first commit lost its `Initial snapshot` title.
- Reports and scans scheduled while the clock was ahead no longer wait for that date once it is corrected.
- An error announced before a restart gets its `recovery` notice after it, and is not announced again while it lasts.
- Alerts queued while the clock was more than a day ahead are sent once it is corrected, not on that date.
- An AI summary whose last provider times out reports `timeout`.
- A file with too many matches of a redaction rule is left out of the AI summary. It left the whole commit without one,
  and a name with too many left the whole report without one.
- Several mounts on one directory are watched once.
- Fetch intervals and backoff count from the end of the previous attempt, and only the exact remote branch is
  fetched.
- A repository that failed to start refreshes its sources before it is retried.
- A long Slack message is split between lines. Cutting it every 12,000 characters could leave a path in two messages.
- A message that a program other than the kernel sends to the Audit socket no longer ends the attribution by Audit
  until the daemon is restarted.
- With OpenRC, `rc-service fsledger restart` checks the configuration before it stops the daemon. An invalid one left
  the service stopped.
- The `.deb` of a build made after a tag, such as `v1.1.0-5-g1a2b3c4`, sorts after that release instead of before it.
- Hundreds of files that carry large extended attributes, up to 1 MiB each, no longer take gigabytes of memory when
  they are created, changed or deleted.
- A restart no longer forgets a filesystem mounted below a source on a directory whose name is not valid UTF-8. If it
  was not mounted again by then, its files were reported and recorded as deleted.
- The archives and the `.deb` carry the licenses of the libraries that are inside of the programs.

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

[Unreleased]: https://github.com/inode64/fsledger/compare/v1.2.0...HEAD
[1.2.0]: https://github.com/inode64/fsledger/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/inode64/fsledger/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/inode64/fsledger/releases/tag/v1.0.0
