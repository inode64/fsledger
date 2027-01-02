# fsledger

**Know which file changed, who changed it, and how to get it back.**

[English](README.md) | [Español](README.es.md)

fsledger watches the files that you choose on a Linux server, such as `/etc` or a website. It keeps their versions
in Git and records the user and the program behind each change, even through `sudo`, when Linux can tell.
There is no server, agent or database to set up: a daemon and a command.

![A terminal session: the Git log of fsledger names alice as the user who edited sshd_config, the diff shows
PermitRootLogin changed to yes, and fsledger restore brings the previous file back](assets/demo.svg)

In this session on Debian 13, alice allowed root logins over SSH with `sudo`. fsledger tells who did it, shows the
line that changed and brings the previous file back. A writer that it cannot identify is recorded as unknown, and
the change is kept all the same.

## Quick start

On Debian 12 or later and Ubuntu 24.04 or later, on x86-64:

```sh
curl -fLO https://github.com/inode64/fsledger/releases/download/v1.2.0/fsledger_1.2.0_amd64.deb
sudo apt install ./fsledger_1.2.0_amd64.deb
sudo rm /etc/fsledger/services/web-polling.yaml    # an example that needs your mail settings
sudo systemctl enable --now fsledger
```

It is now recording `/etc`. Change a file there, wait a few seconds and look at it:

```sh
sudo git -C /var/lib/fsledger/repos/system log -p -1
```

Git keeps the contents of what you watch, secrets included, in a directory that only root can enter: read
[Data protection](#data-protection) before you add more paths. For arm64, other distributions and building from
source, see [Installation](#installation), and [Configuration](#configuration) for alerts and for watching a website.

fsledger runs every day on the production servers that its author maintains. The [changelog](CHANGELOG.md) tells what
each version changes, and [SECURITY.md](SECURITY.md) how to report a vulnerability in private. To check the health of
your services as well, see [Sermo](https://github.com/inode64/Sermo).

## Contents

- [Why fsledger](#why-fsledger)
- [Use cases](#use-cases)
- [Features](#features)
- [Malware detection and incident response](#malware-detection-and-incident-response)
- [Comparison with similar tools](#comparison-with-similar-tools)
- [Architecture](#architecture)
- [Requirements](#requirements)
- [Installation](#installation)
- [Getting started](#getting-started)
- [Configuration](#configuration)
- [Everyday use](#everyday-use)
- [Integration with other tools](#integration-with-other-tools)
- [Data protection](#data-protection)
- [License](#license)

## Why fsledger

Most integrity checkers tell you that a file changed. fsledger also shows how it changed
and who changed it when Linux can tell, and gives you the previous version back.

- **The whole answer in one tool.** What changed and when, the contents before and after
  in Git, and the observed user and process.
- **Nothing else to run.** Two static binaries and a local catalog: no agent manager,
  indexer, database server, or dashboard. Publish history to the Git server you already use.
- **Leaves your system as it was.** No `.git` inside your directories, and Audit is used
  passively: fsledger never installs rules or takes control of auditd.
- **Built for production servers.** Real-time detection with fanotify and inotify,
  reconciliation for what events can miss, scheduled scans for large trees and remote
  filesystems, and queues that survive restarts.
- **Quiet alerts.** Grouped notifications, filters by user, command, or path, deferred
  commits for noisy files, and scheduled reports.
- **Recovery included.** Compare versions and restore one into a separate directory or
  in place.

## Use cases

- **Investigate suspected malware.** Identify unexpected scripts, altered application
  files, or changes to startup configuration in the paths you monitor.
- **Understand configuration changes.** Keep versions of `/etc` and your applications'
  configuration to compare their previous and current states.
- **Monitor websites and services.** Detect changes to contents, file types, symlink
  targets, permissions, and ownership, compared with the previous observation.
- **Review activity without following every event.** Receive grouped alerts or scheduled
  reports with the affected paths and observed changes.
- **Handle each service's needs separately.** Store the configuration you want to version
  in Git and use metadata inventories for trees whose contents you do not need to archive.
- **Share history beyond the server.** Publish repositories to your Git server and,
  if explicitly enabled, apply changes from a trusted branch.

## Features

- **Automatic Git history.** Each repository keeps an independent copy of its sources,
  with grouped commits and recognizable paths. It does not add `.git` to application
  directories.
- **Integrity monitoring.** Compare each observation with the previous one: content hash,
  file type, symlink target, permissions, and ownership. SHA256 is the default algorithm.
- **Context for investigations.** Use information available from fanotify, `/proc`,
  and Linux Audit to enrich changes with user and process details. If the actor cannot
  be identified, the change is still recorded with an unknown actor.
- **Detection adapted to your environment.** Combine fanotify, inotify, and reconciliation,
  or use interval or cron scans when you prefer scheduled traversal.
- **Noise control.** Filter alerts by user, command, or path, group notifications,
  and defer commits for frequent changes while retaining the latest observed pending version.
- **Alerts and reports.** Send alerts by email or Slack and scheduled summaries by email.
  Pending queues survive restarts.
- **Recovery from recorded versions.** Inspect Git diffs, preview a restore, and extract
  an earlier version to a separate directory before deciding what to put back into service.
- **Optional AI.** Add summaries to commits or reports, with path selection and redaction
  rules applied before information is sent to the provider.
- **Optional deduplication.** A separate service makes identical files share their blocks
  on btrfs or reflink XFS, as duperemove does, without changing their contents.
- **CLI administration.** Validate configuration, check status, diagnose capabilities,
  run full scans, and restore recorded versions. Includes OpenRC and systemd integration.

## Malware detection and incident response

An unexpected write can be the first visible sign of a compromised website or service.
fsledger makes those writes easier to notice and investigate: alerts identify affected
paths, integrity checks compare them with the previous observation, and Git history lets you
inspect the recorded contents before and after a change.
Hash and attribute comparisons can reveal an unexpected change without knowing the
malware family or the vulnerability involved in advance.

| Observed change | How fsledger helps |
| --- | --- |
| A script appears in a monitored web directory | Records the addition and can send a change alert. |
| PHP or JavaScript code is modified | Records hash differences; Git profiles also preserve contents for review. |
| Cron jobs, service settings, or SSH keys change | Records content and permission changes and user/process evidence. |

These signals need investigation: a legitimate deployment can produce the same kinds
of changes. A Git commit or a delivered alert does not mean that a change is legitimate,
and Git history can contain malicious versions as well as legitimate ones.

### Example: PHP2Shell

[Aikido's PHP2Shell article][php2shell] discusses CVE-2026-109618 and CVE-2026-109619.
The [PHP advisory of 21 October 2026][php-security] confirms critical remote code
execution vulnerabilities and lists the fixes. Apply the relevant PHP or distribution
security updates; installing fsledger does not close those vulnerabilities.

As an illustrative scenario, suppose an attacker gains code execution and then writes
a web shell into a monitored `/srv/www` tree or modifies an existing PHP file.
If fsledger observes that write, it can record the change, notify your team, and retain
the contents in a Git profile. The recorded differences show what changed in the file,
even when the filename itself looks ordinary.
This illustrates filesystem monitoring, not a detector specific to those CVEs or a
claim about how they have been exploited.

### Make monitoring useful before an incident

1. **Establish trust first.** Review a clean deployment before you start monitoring it:
   the [first inventory](#integrity) is the state later changes are compared with.
   Starting monitoring on an already infected server records the infected state as normal.
   Review the changes that each deployment produces.
2. **Select paths for the evidence you need.** Include application code and relevant
   configuration, scheduled jobs, and access keys. Consider upload directories too:
   excluding an entire writable tree can hide unexpected scripts. Use a DB profile
   where retaining contents would expose secrets or consume too much space, and review
   [exclusions and reserved paths](#data-protection).
3. **Enable timely alerts and verify delivery.** Use `watch.backend: auto`, keep
   reconciliation and full hash scans enabled, and keep `integrity.hash.on_event: true`.
   Select a configured destination in `notifications.use` and include `change`,
   `error`, and `recovery` in `notifications.events`.
   Check `fsledger doctor` and `fsledger status`, then confirm
   that a controlled change produces an alert. The nightly `web-polling` example reports
   file changes on its report schedule; it is not configured for prompt change alerts.
4. **Keep evidence beyond the affected host.** Publish Git history to a private remote
   and protect backups and notifications independently. Local state and a writable Git
   remote are not tamper-proof: an attacker with sufficient privileges can alter evidence
   or stop monitoring. Publication copies Git history, not the complete integrity catalog.
5. **Investigate before restoring.** Preserve evidence and contain the affected service.
   Review the alerts and reports for the affected paths; with the daemon stopped, `verify`
   rescans every source and records in the catalog the changes not observed yet.
   For Git profiles, review the history and
   [restore a verified version to a separate directory](#everyday-use). Fix the entry
   point before returning the service to production. Restoring recorded files neither
   removes every extra malicious file nor proves the host is clean; DB profiles retain
   no file contents to restore.

fsledger provides evidence about observed filesystem changes. It does not block exploit
requests or process execution, classify files as malware, or remove infections. An attack
that only uses memory, reads secrets, or changes data outside the monitored paths may
leave no evidence in fsledger. Detection also depends on exclusions, watcher coverage,
scan timing, and notification delivery. Use it alongside patching, least privilege,
application protection, logs, and independent backups.

## Comparison with similar tools

Each tool covers part of the same need. This summary follows each project's public
documentation as of October 2026; check it for the version you use.

| Tool | Real time | Who changed it | Previous contents | Alerts | Needs a server | Platforms |
| --- | --- | --- | --- | --- | --- | --- |
| **fsledger** | Yes | When Linux reports it | Git, with restore | Email, Slack, reports | No | Linux |
| [FIM][achiefs-fim] | Yes | With auditd | No (event history) | Through an indexer | No | Linux, macOS, Windows |
| [Wazuh FIM][wazuh-fim] | Yes | Who-data (Audit) | Text diffs | Wazuh server | Yes | Linux, Windows, macOS, others |
| [AIDE][aide] | No | No | No | Check reports | No | Unix-like |
| [etckeeper][etckeeper] | No | No | `/etc` in Git | No | No | Unix-like |
| [gitwatch][gitwatch] | Yes | No | Git | No | No | Linux, macOS |

fsledger takes the user and process from fanotify, `/proc`, and the Audit rules you already
have, without installing any; a writer it cannot identify is recorded as unknown and the
change is still kept. Wazuh adds its own Audit rules for who-data, and FIM needs auditd.

**FIM** and **Wazuh FIM** suit mixed Linux, Windows, and macOS estates, or teams that already
collect security events in an indexer or SIEM. fsledger can run alongside them on Linux
servers to keep contents and recovery points.

**AIDE** suits periodic verification against a baseline that you initialize and update
explicitly, while fsledger compares each observation with the previous one and records
every change it observes.

**etckeeper** suits the history of `/etc` and its relationship with package updates, and
**gitwatch** suits automatic commits of a working directory as you save files.

**fsledger** suits Linux servers where you want, in one self-contained tool, to know what
changed, inspect and recover earlier contents, see who did it when possible, and receive
grouped alerts, without running a server or an indexer. Git and DB profiles can monitor the
same sources: contents where you want history, metadata only where contents are secret or
too large to archive.

## Architecture

fsledger organizes monitoring around your services: you choose what to watch,
what to preserve, and how to receive the results. You can start with a single directory
and add profiles with different policies as your needs grow.

```mermaid
flowchart LR
    sources["Configuration and files"] --> ledger["fsledger: detects and organizes"]
    ledger --> history["Git: content history"]
    ledger --> catalog["Catalog: state and integrity"]
    ledger --> alerts["Optional alerts and reports"]
    history --> remote["Optional Git publication"]
```

**History kept separate from applications.** Git repositories store their own copies;
from Linux 5.18, worktree copies of large files share the sources' blocks when both are
on one btrfs or XFS (reflink) filesystem. DB profiles preserve metadata without
duplicating file contents. Both maintain an integrity catalog. Monitoring leaves the
sources unchanged unless you explicitly enable bidirectional synchronization. The CLI
also supports restoring files on request. Deduplication, if you run it, is a separate
service that only changes how identical files share their blocks.

**Continuity for everyday operations.** Watchers detect events, and reconciliation checks
the state on disk. An unstable file retains its last valid copy while other files can
continue to be processed. Pending notifications are stored durably, and remote publication
failures do not stop local history from being recorded.

**Control per repository.** Each profile serializes its copy and Git operations,
while different repositories can work concurrently. A shared budget limits scanning work.
Report preparation and alert delivery run outside the copy and commit work.

The `fsledgerd` service handles monitoring, and the `fsledger` CLI provides administration.
Git preserves history, while a local Pebble catalog stores the inventory and pending work.
No additional database server is required.

## Requirements

- **Linux** to run the daemon and CLI.
- **Git 2.36 or later** for content repositories: older versions do not sync commits to disk and lack
  `git cat-file --batch-command`, with which AI summaries and incoming changes read contents.
- **Go 1.27.5 or later and Make** to build from source. Production binaries are built
  without CGO and do not require Go to be installed at runtime.
- Read permissions on the sources and write permissions on state directories.
  fanotify may require additional privileges; automatic mode provides alternatives
  using inotify and polling.
- Access to a Git remote, notification transport, or AI provider only if you enable
  those features. Schedules with a time zone require the corresponding IANA time zone data.

## Installation

**Review the profiles before the first start.** The default configuration loads both
examples. `system` records configuration files in Git. `web-polling` scans `/srv/www` nightly
and enables email alerts and reports. Configure [email-ops](examples/notifiers/email-ops.yaml)
before using it. To start with only `system`, set `repositories: [services/system.yaml]`
under `paths` in `/etc/fsledger/fsledger.yaml`. See [Getting started](#getting-started)
to validate the selection.

### Prebuilt packages for Linux x86_64 and arm64

Each published [GitHub release](https://github.com/inode64/fsledger/releases) attaches,
after the project checks pass:

- `fsledger_<version>_amd64.deb` and `fsledger_<version>_arm64.deb` for Ubuntu and Debian;
- `fsledger-<tag>-linux-x86_64.tar.gz` and `fsledger-<tag>-linux-arm64.tar.gz` for other
  distributions, with both binaries, the manual pages, the configuration examples, the
  systemd and OpenRC service files and the [MCP description](#mcp-server);
- `fsledger-linux-<arch>` and `fsledgerd-linux-<arch>`, the bare executables, where
  `<arch>` is `x86_64` or `arm64`;
- the same assets built for newer CPUs, named after their level, such as
  `fsledger_<version>_amd64v3.deb`, `fsledger-<tag>-linux-x86_64-v3.tar.gz` and
  `fsledger-linux-x86_64-v3`: x86-64 levels `v2`, `v3` and `v4`, and ARMv8.1 as `arm64v8.1`
  and `arm64-v8.1`;
- `LICENSE` and `SHA256SUMS`.

The binaries include the release tag in `--version` and are built without CGO. The assets
without a level target the baseline of each architecture, so they run on older CPUs too:
`GOAMD64=v1` on x86-64 and ARMv8.0 on arm64. The others use the instructions of their
microarchitecture level: they refuse to start on a CPU without them, and their `.deb`
refuses to install there. ARMv8.1 adds the LSE atomics, the only later ARM feature Go uses.
To see what your CPU supports:

```sh
/lib64/ld-linux-x86-64.so.2 --help | grep supported    # x86-64 levels
grep -qw atomics /proc/cpuinfo && echo ARMv8.1          # arm64
```

Download `SHA256SUMS` with the assets you need and verify them before use:

```sh
sha256sum --check --ignore-missing SHA256SUMS
```

#### Ubuntu and Debian

```sh
sudo apt install ./fsledger_1.2.0_amd64.deb    # or fsledger_1.2.0_amd64v3.deb, fsledger_1.2.0_arm64.deb
sudoedit /etc/fsledger/fsledger.yaml
sudo fsledger check
sudo systemctl enable --now fsledger
```

The package requires Git 2.36 or later, available from Ubuntu 24.04 and Debian 12. It
installs both binaries, the manual pages, the bash completion, the systemd units, and the
example configuration in `/etc/fsledger`, which upgrades never overwrite once you edit it. It
neither enables nor starts the services; an upgrade restarts only those that are running.
`apt remove` keeps `/var/lib/fsledger` and `/var/log/fsledger`, which hold the recorded
history, and `apt purge` also deletes the configuration.

#### Other distributions

```sh
tar -xzf fsledger-v1.2.0-linux-x86_64.tar.gz
cd fsledger-v1.2.0-linux-x86_64
sudo install -m 0755 fsledger /usr/bin/fsledger
sudo install -m 0755 fsledgerd /usr/sbin/fsledgerd
```

Copy `examples/` to `/etc/fsledger` keeping its `0700` and `0600` permissions, the manual
pages from `man/`, `mcp-programs/fsledger.yml` to `/usr/share/mcp-programs`,
`bash-completion/fsledger` to `/usr/share/bash-completion/completions`, and the unit in
`systemd/` or the scripts in `openrc/`, as `make install`, `make install-systemd` and
`make install-openrc` do.
Review the configuration as described in [Getting started](#getting-started) before running the daemon.

### Gentoo

The [inode64 overlay](https://github.com/inode64/inode64-overlay), which is in the official list of repositories, has the
latest release. As root (on arm64, write `~arm64`):

```sh
emerge --ask --noreplace app-eselect/eselect-repository dev-vcs/git
eselect repository enable inode64-overlay
emaint sync -r inode64-overlay
echo 'app-forensics/fsledger ~amd64' >> /etc/portage/package.accept_keywords/fsledger
emerge --ask app-forensics/fsledger
```

It installs both binaries, the manual pages, the bash completion, the systemd units, the OpenRC
script and the example configuration in `/etc/fsledger`. It neither enables nor starts the
service: continue with `fsledger check` and the last steps of [OpenRC](#openrc) or [systemd](#systemd),
without the `make` commands.

That installs the latest release. To build the current `main` branch instead, accept `app-forensics/fsledger **`.

### Building from source

```sh
git clone https://github.com/inode64/fsledger.git
cd fsledger
make build
sudo make install
```

Installation adds both binaries, the manual pages, the bash completion, and configuration examples.
It does not overwrite existing configuration files or start the service.
The default destinations are `/usr/bin/fsledger`, `/usr/sbin/fsledgerd`, and
`/etc/fsledger`. You can adjust them using `PREFIX`, `SYSCONFDIR`, and the other
installation variables in the [Makefile](Makefile); `DESTDIR` supports package staging.

Make uses `GOAMD64=v1` by default to maintain compatibility with older x86-64 CPUs.
You can identify a build with `make build VERSION=v1.2.3` and check the result
using `fsledger --version`.

For development, install Go, Python 3, Node.js and pnpm 12.
Run `make tools` and `make check`. The latter includes `make deadcode`,
which checks both binaries together and reports unreachable functions, unused test helpers
and functions reachable only with tests. `make lint-production` checks for unused declarations
and parameters without test callers. `make check` runs four of its steps at once, or one by one
with `GATE_JOBS=1`, and installs the tools again when their versions change.

### OpenRC

After `make install`, install the init script and its settings:

```sh
sudo make install-openrc
sudoedit /etc/fsledger/fsledger.yaml
sudo rc-service fsledger checkconfig
sudo rc-update add fsledger default
sudo rc-service fsledger start
sudo rc-service fsledger status
```

You can select a different YAML file in `/etc/conf.d/fsledger` using `fsledger_config`.
To apply configuration changes, run `sudo rc-service fsledger restart`.

### systemd

After `make install`, install the units:

```sh
sudo make install-systemd
sudoedit /etc/fsledger/fsledger.yaml
sudo fsledger check
sudo systemctl daemon-reload
sudo systemctl enable --now fsledger
sudo journalctl -u fsledger -f
```

To apply configuration changes, run `sudo systemctl restart fsledger`.
The [included unit](packaging/fsledger.service) starts after local and remote filesystems and
restricts writable paths; adjust its configuration if you customize storage or enable writes to
the sources. Deduplication has [its own unit](#deduplication).

### Upgrading

Download or check out the new source version, rebuild, and install the binaries
with `sudo make install-bin install-man install-completion install-mcp`. This updates the binaries,
the manual pages, the bash completion and the MCP description without adding example profiles.
Update the systemd units with `sudo make install-systemd`, followed by `sudo systemctl daemon-reload`,
or the OpenRC script with `sudo make install-openrc`. Do not use `sudo make install` to upgrade: it
puts back the example profiles you deleted, which the daemon loads if their directory is in
`paths.repositories`.
Validate the YAML with the new CLI and restart the service
to use the new executable. Keep the previous version so you can revert an upgrade if needed.

With the `.deb` package, install the new release with `sudo apt install ./fsledger_<version>_amd64.deb`:
it keeps your configuration and restarts the service if it is running.

On Gentoo, run `emerge --ask --update app-forensics/fsledger` and restart the service. Portage leaves
its changes to `/etc/fsledger` for `dispatch-conf` or `etc-update`: reject there the example profiles
that you deleted.

## Getting started

Review the main configuration and profiles before the first startup:

```sh
sudoedit /etc/fsledger/fsledger.yaml
sudoedit /etc/fsledger/services/system.yaml
sudo fsledger check -c /etc/fsledger/fsledger.yaml
sudo fsledger doctor -c /etc/fsledger/fsledger.yaml
```

`check` validates the options and selected paths. If you specify a port in a mail DSN,
Slack webhook, AI endpoint or Git URL, it must be between 1 and 65535. A successful
check does not establish that the remote service is reachable.

`doctor` checks the environment's capabilities and shows the available detectors.
For an initial foreground run with the service stopped:

```sh
sudo fsledger run -c /etc/fsledger/fsledger.yaml
```

Stop that run before starting the OpenRC or systemd service. The daemon prepares
repositories automatically and performs an initial scan by default; on an empty catalog
it records every entry as created (see [Integrity](#integrity)). A polling profile
with `on_start: false` waits for its schedule.

With the service running, you can check its status and the history of `system`:

```sh
sudo fsledger status
sudo git -C /var/lib/fsledger/repos/system log --stat
sudo git -C /var/lib/fsledger/repos/system log -p -- etc/ssh/sshd_config
```

Mirror paths preserve the structure relative to `/`: for example,
`/etc/ssh/sshd_config` is stored as `etc/ssh/sshd_config` inside the repository.
You can inspect and extract versions with standard Git tools.

## Configuration

The main configuration defines shared policies and where to load profiles from.
Each repository can adjust its own options. Omitted fields inherit the global value,
and unknown fields are rejected to catch configuration errors.

### Paths and reusable profiles

A minimal main configuration file:

```yaml
paths:
  repositories: [services]
runtime: /run/fsledger
storage:
  path: /var/lib/fsledger/repos
```

A `services/system.yaml` profile for versioning configuration:

```yaml
type: git
paths:
  - /etc
  - /usr/src/linux/.config
  - /var/spool/fcron/*.orig
notifications:
  use: []
```

Profile paths are relative to the main YAML file. In a directory, fsledger loads only
`.yaml` and `.yml` files directly inside it. Both `system.yaml` and `system.yml` name the
repository `system`, so keeping both produces a duplicate name error. You can list a file
with a different suffix explicitly. For example, `repositories: [services/system.conf]`
loads the YAML file as `system.conf`.

Run `fsledger check` after each correction. Once the files load, fsledger checks
notifiers and AI profiles in name order within each group. It also checks repositories
in name order when validating their AI and report settings. If a report references
a missing destination, the error names both the repository and the destination.

Sources use absolute paths or patterns over them.
Missing entries are skipped without error and included when they appear in a subsequent
reconciliation. An entry or pattern that cannot be read (permission denied, I/O error, stale
handle, symlink loop) is skipped too, but never taken as deleted: the daemon keeps what it
recorded there, and `verify` refuses to run until it can be read again. The paths that a partly
unreadable pattern still matches stay selected.
Likewise, the mount points that hold a source or lie inside one are recorded, across
restarts too: while nothing is mounted at one of them, the repository waits instead of
recording its tree as deleted, sends an error notice, and `status` lists the point under
`unmounted_paths`. It resumes once any filesystem is mounted there again, even a
different or blank one, and records what it holds, deletions included, while Git keeps the
history; `verify --forget-unmounted` forgets a point that is gone for good. Volatile
filesystems such as tmpfs, and FUSE or eCryptfs mounts that users make themselves, are not
recorded, so unmounting one inside a source reads as deletion. Any other filesystem mounted for a while,
such as a loop-mounted image, a snapshot or a systemd-homed home, makes the repository wait
once unmounted: exclude its mount point. Keep removable or automounted volumes in
repositories of their own.
Selection supports `*`, `?`, and `[...]` within each path component;
recursive `**` patterns are reserved for exclusions and other filters that support them.

You can use `${HOST}` or `$HOST` in YAML values and keys. They expand to the `HOST`
environment variable or, if it is unset, the system hostname.
See the [complete configuration example](examples/fsledger.yaml) to add reusable
exclusion profiles, notifiers, and templates.

### Continuous or scheduled monitoring

`watch.backend: auto` selects detectors based on the available capabilities and maintains
reconciliation. An event names the path that a program used: a file written through one of its
hard links appears at once under that name, and under the others at the next reconciliation.

To scan a tree on a specific schedule, use a DB profile with polling:

```yaml
type: db
paths: [/srv/www]
watch:
  backend: polling
  reconcile:
    schedule: "15 3 * * *"
    timezone: UTC
    on_start: false
    on_stop: false
integrity:
  hash:
    full_scan_schedule: "15 3 * * *"
    full_scan_timezone: UTC
```

This example scans the tree and computes full hashes at 03:15 UTC. You can use
intervals or five-field cron expressions. To run both scans at 03:15 Madrid time,
set `watch.reconcile.timezone` and `integrity.hash.full_scan_timezone` to
`Europe/Madrid`. Reports use their own `reports.timezone`. All three default to UTC.
Keep `TZ=` and `CRON_TZ=` out of the cron expressions.

Scans and reports use the same cron syntax. The following examples use UTC.

| Schedule | Runs each day |
| --- | --- |
| `*/5 3 * * *` | Every five minutes from 03:00 through 03:55 |
| `0-5 3 * * *` | Every minute from 03:00 through 03:05 |
| `5,15 3 * * *` | At 03:05 and 03:15 |

Run `fsledger check` before restarting. It rejects ranges starting with a wildcard
such as `*-5` and lists with missing values such as `5,,15`.

A scheduled scan observes the state when it runs. It cannot capture changes that
appear and disappear between scans. The [complete nightly profile](examples/services/web-polling.yaml)
adds email alerts and reports.

In `fsledger status`, `scan.skipped` counts missed cron occurrences for both ordinary
and full scans since the daemon started. After a long pause, the daemon limits how
many past occurrences it counts. If `scan.skipped_approximate` is true, treat the
total as a lower bound until the next restart. Interval schedules do not add to it.

### Integrity

Git and DB repositories maintain an inventory of hashes and attributes. Each observation
is compared with the previous one: a difference in content hash, file type, symlink target,
permissions, or ownership (`hash`, `type`, `target`, `mode`, `uid`, `gid`) is recorded as a
change. Other attributes (size, `ctime`, `atime`, `btime`, inode) are kept in the inventory but never
produce a change on their own. In web trees,
`integrity.directories: false` leaves directory entries out of the inventory while
the files inside are still monitored.

Extended attributes and ACLs are always recorded and compared only when a repository
selects them with `integrity.xattrs: true` (this includes file capabilities set with
`setcap` and security labels) and `integrity.acl: true`. If a source's filesystem does
not support a selected comparison, `doctor` warns about it, and the daemon logs it at
start and keeps a warning in the repository status.

Changing only the modification time (`mtime`) of the same file triggers a `T` alert
if the new time is **more than one hour** before its birth time (`btime`). An exact
hour does not qualify. If the filesystem supplies no birth time, this check is skipped.
A reported birth time of zero is the Unix epoch (1970-01-01 00:00 UTC).

Restoring timestamps in place with `touch -d` or `cp -p` can trigger this rule.
The same applies when `tar` or `rsync -a` restores times on existing directories
unless `integrity.directories` is false. Replacing a file while preserving its timestamps
(`tar`, `rsync -a`, `unzip`) only triggers a change if another compared field differs. Alerts
and reports also flag the gap on other changes, including creations and deletions, when it exceeds one hour.

`integrity.hash.algorithm` selects the hash, SHA256 by default. With `on_event: true`
files are hashed as their events arrive, and `full_scan_interval` or `full_scan_schedule`
rehash every file periodically. Changing the algorithm reports every regular file as a
content change when it is next hashed. `xxhash64` is not cryptographic: a deliberate
collision can hide a content change.

The first inventory of a repository is the starting point for later comparisons, so review
the sources before you start monitoring them. The first scan of an empty catalog records
every entry as created. This can trigger change alerts, reports and a separate inspection
for suspicious content.

To build the inventory silently, stop the daemon and set `notifications.use: []`,
`notifications.suspicious.use: []` and `reports.enabled: false` for that repository.
Run `verify`, then restore all three settings before restarting the daemon. An empty
`notifications.suspicious.use` skips inspection. Re-enabling it leaves unchanged files
uninspected. Keep its destinations enabled if you want findings from the first scan.

With the daemon stopped, `verify` rescans every source, records the differences in the
catalog and queues their notifications, which the daemon sends when it runs again. It
does not commit to the Git mirror; the daemon's next reconciliation does. It exits with
status 0 when nothing changed, 2 when it recorded changes (also on a first inventory),
and 1 when it fails or finds no changes but leaves out files that keep changing, which
it lists in `unstable_paths`. A Go runtime crash also exits with 2, so scripts should
also check that it printed its JSON result:

```sh
sudo fsledger verify --repository system
```

### Alerts and reports

Immediate alerts support email and Slack, templates, and change grouping.
Change alerts of one repository and destination share a delivery window
(`notifications.batch_window`, growing up to `max_batch_window`). With
`notifications.debounce: 5m` an alert also waits until five minutes pass without another
change, but never longer than `max_batch_window` after the first one. A repository profile
may set its own `notifications.debounce`, or `0s` to disable the inherited one.

A profile can also set how long fsledger groups each actor's changes before a commit.
`commit.debounce` measures quiet time from the latest event in the group. The maximum
wait, `commit.max_delay`, runs from the earliest event. Both use event timestamps even
when the detectors deliver events out of order. For example, with `commit.debounce: 1s`
and `commit.max_delay: 10s`, two events 200 ms apart become eligible for commit 1.2 seconds
after the first. In the last tenth of `max_delay`, two seconds without changes are enough
to avoid committing a file halfway through a periodic rewrite. A scheduled reconciliation
waits for pending groups to close.

Every email alert and report ends with a signature that includes the fsledger version
and project URL. One blank line separates the body from the signature even if the
template ends in several LF or CRLF line breaks. When grouping change alerts, fsledger
allows up to 512 KiB for the subject and body including the signature, before MIME
encoding. A single delivery over that limit goes out on its own.

Slack messages have no signature. Long messages split at line breaks where possible.
Each post holds up to 12,000 characters after escaping `&`, `<` and `>`. If a later part fails
and the message text stays the same, the retry starts at the first unconfirmed part.

If a Slack webhook returns HTTP 429, fsledger pauses that webhook for the time in
`Retry-After` (up to 24 hours). The value can be a future HTTP date or a number of
seconds. For example, `Retry-After: 300` requests a five-minute pause. The queue
keeps its usual retry delay if that is longer.

`notifications.ignore` filters change alerts by user, command, or path; it does not alter
the inventory or reports. `commit.defer` lets you defer commits
for specific paths or actors until another non-deferred change or a `flush`.
There is no maximum delay, and the latest observed pending version survives restarts.

`notifications.suspicious.use: [email-ops]` sends a separate alert when an added or rewritten
PHP file, image, `.htaccess`, `.user.ini` or `php.ini` looks like malicious code, even if
`notifications.ignore` silences that path. The alert gives the reason and, when available,
the source line number. It omits file contents and bypasses `notifications.debounce`.
fsledger reads the file when its group of changes ends, after `commit.debounce` without
another change or `commit.max_delay` at most. It skips files deleted before then.
A finding calls for review. A file can still be unsafe even if no rule matches.
Use `notifications.suspicious.ignore` to skip files you have already reviewed.

Inspection covers files up to and including 8 MiB. Larger PHP and configuration files
produce a low-level `too-large` finding. Larger images are skipped without a finding.
The image extensions checked are `.jpg`, `.jpeg`, `.png`, `.gif`, `.ico`, `.bmp`, `.webp`,
`.tif` and `.tiff`.

`notifications.ignore_known_files` can suppress creations and deletions of regular files
with an exact known SHA256 and permission mode. Each rule requires `paths`, `sha256`
(64 lowercase hexadecimal digits) and `mode` (for example `0644`). All three must match.
Write octal modes with a leading zero. For example, `fsledger check --effective`
prints `0644` as decimal `420`. Use `0000` for no permissions. Omitting `mode` or
setting it to `null` makes the configuration invalid.

At least one pattern in `paths` must match the complete file path. For example, `/srv/www/cache/*`
selects files directly inside the cache. Use `/srv/www/cache/**` or `/srv/www/cache/`
to include nested files with the same hash and mode.

This rule matches only `/srv/www/cache/placeholder` with the specified permissions
and content (`placeholder` followed by a single newline). If that path becomes a
directory, the rule leaves alerts for files inside it enabled.

```yaml
notifications:
  ignore_known_files:
    - paths: [/srv/www/cache/placeholder]
      sha256: 2f73349cfc4630255319c6c8dfc1b46a8996ace9d14d8e07563b165915918ec2
      mode: 0644
```

Content changes, permission changes and replacements of existing files still alert,
including a replacement with the known content. Missing hashes and other hash algorithms
do not match. Inventory and scheduled reports retain these observations. Use narrow paths
and reviewed content; this is intended for generated placeholders, not application code.

Reports have their own schedule. This fragment can be added to the main YAML file
or a profile and requires a configured `email-ops` email notifier:

```yaml
reports:
  enabled: true
  format: summary
  schedule: "0 8 * * *"
  timezone: Europe/Madrid
  use: [email-ops]
  send_empty: false
```

`summary` brings together totals for the period and a sample of paths; `detailed` sends
the details split into bounded parts. Reports are disabled by default.
Their journal is independent of immediate alerts and preserves pending evidence
across restarts or delivery failures. Gaps in observation are flagged as incomplete
coverage. Counts represent observations, not commits or unique files.

You can configure the transport using the [email](examples/notifiers/email-ops.yaml)
and [Slack](examples/notifiers/slack-ops.yaml) examples, and customize alerts with the
[included templates](examples/templates). Report schedules are independent of scanning:
choose their timing based on how long your scans actually take.

### Git publication and synchronization

To publish a Git repository's history, add this to its profile:

```yaml
storage:
  git:
    remote: ssh://git@git.example/configuration.git
    branch: main
    push_interval: 1m
    push_timeout: 30s
```

`remote` accepts an SSH or HTTPS URL, an absolute local path, or a Git remote name
such as `origin`. An empty string disables publication. SSH URLs must include the
repository path. Run `fsledger check` to catch a missing path (`ssh://git@git.example`)
or unsupported SCP syntax (`git@git.example:configuration.git`) before publishing.
This check does not contact the Git server.

Configure credentials in SSH or, for HTTPS, in a Git credential helper. fsledger ignores
`/etc/gitconfig` and `~/.gitconfig`, so configure named remotes and helpers in the
mirror itself. For example, to set the helper for the `system` mirror, run
`git -C /var/lib/fsledger/repos/system config credential.helper HELPER`.

fsledger publishes only the specified branch, without force pushes, and retries network
failures while continuing to record local changes.

Give each repository its own branch. On the same remote, `app/web` and `app/log` can
coexist. Git rejects `app` alongside `app/log` because the second name starts with
the first followed by `/`. `fsledger check` detects these conflicts for identical URLs
and local paths that resolve to the same destination through trusted links. If you
use remote names, check their destinations in each mirror.

If you also want to apply changes from that branch, enable
`storage.git.bidirectional: true`. Publish the local history first and work from
a clone of that same history. Only *fast-forward* updates are accepted; pending local
changes take priority, and conflicts require manual resolution.

This option allows sources to be modified with the daemon's permissions: use a trusted
branch and authorize its writable paths in systemd. Replacements are atomic per file,
not across the entire tree; an interruption can leave partial changes, and there is
no automatic rollback. The journal allows pending work to be recovered after a restart.
See [fsledger.yaml(5)](packaging/man/fsledger.yaml.5) for details.

### AI summaries

AI profiles are loaded from `ai/`, alongside the main YAML file. To add summaries
to a Git repository's commits, select an existing profile and the allowed paths:

```yaml
ia_commit: [resumen]
ia_include: [/etc/ssh/sshd_config]
```

OpenAI, Anthropic, and OpenAI-compatible endpoints are supported. Redaction rules
are applied to paths and contents before building the diff sent to the provider.
Files named `.env` or `wp-config.php`, and copies such as `.env.local` or
`wp-config.php.bak`, are never sent, even if `ia_include` selects them.
Each provider has a `timeout` of 5 seconds by default and at most 20 seconds. Preparation
and all attempts share one deadline, the longest configured timeout or 5 seconds,
whichever is greater. A provider response body over 64 KiB is rejected even if the
summary itself is short. If all attempts fail, the commit keeps its usual message.

Both kinds of summaries are disabled by default. To summarize reports independently
of commits, use `reports.ai` in a Git or DB profile. This example requires the
`email-ops` notifier and the `resumen` AI profile.

```yaml
reports:
  enabled: true
  use: [email-ops]
  ai:
    enabled: true
    profiles: [resumen]
    include: [/etc/ssh/sshd_config]
```

Only selected metadata is sent, without file contents, attribute values or
process commands. Each report part can include up to 32 observations in the
summary request. The masked JSON records and the newlines between them must fit
the smallest `max_diff_bytes` of the selected profiles, up to 64 KiB.
See [fsledger.yaml(5)](packaging/man/fsledger.yaml.5) for profile settings.

### Deduplication

A separate service can make identical files share their blocks on btrfs, or on XFS created
with `reflink=1`, as duperemove does. It never changes file contents, but it changes how
the sources are stored and needs them writable. That is why it runs in a daemon of its own,
with its own configuration, [`/etc/fsledger/dedupe.yaml`](examples/dedupe.yaml), which
accepts only `type: dedupe` repositories and needs its own `runtime` and `storage.path`:

```yaml
# /etc/fsledger/dedupe/srv.yaml
type: dedupe
paths:
  - /srv
```

The daemon rescans on schedule (`watch.backend: polling`) and, after each scan, groups the
regular files of 128 KiB or more by size and hash. The kernel compares their bytes before
sharing them, so a fast hash such as `xxhash64` is enough. With systemd, only the
deduplication unit gets write access to the sources:

```sh
sudo systemctl edit fsledger-dedupe   # [Service] ReadWritePaths=/srv
sudo systemctl enable --now fsledger-dedupe
```

The first pass reads every file. So that it does not slow down other work, add to the same
drop-in `CPUWeight=idle`, `IOReadBandwidthMax=/srv 50M`,
`IOWriteBandwidthMax=/var/lib/fsledger-dedupe 20M` and `MemoryHigh=1G`, which keeps its page
cache from pushing out other services' cache. The bandwidth limits apply to the whole device
holding each path, even while it is idle: at 50 MB/s a first pass over 10 TB takes more than
two days. I/O priorities do not help: NVMe disks usually run the `none` scheduler, which
ignores them.

Exclude what can never be written, such as read-only btrfs snapshots and immutable files:
otherwise they fail as errors on every pass. On XFS a shared block needs new space when it
is rewritten, where an unshared one is rewritten in place, and on a full filesystem that write
fails, so files stay unshared on a filesystem with less free space than
`dedupe.min_free_percent`, 10% of its size by default. btrfs rewrites every block elsewhere,
so there it only protects nodatacow files.

`fsledger status -c /etc/fsledger/dedupe.yaml` shows the last pass under `dedupe`.
If shutdown cuts the pass short, `dedupe.result` is `interrupted` even when low space
prevented sharing. Files already sharing blocks keep them.

`fsledger dedupe -c /etc/fsledger/dedupe.yaml --repository srv` runs one on demand while
the service is stopped. A Git worktree copy that shares blocks with its source keeps the
old blocks, so deduplicate trees that no Git repository on the same filesystem copies.
See [fsledger.yaml(5)](packaging/man/fsledger.yaml.5) for details.

## Everyday use

Run `fsledger --help` for the command list on standard output. Place `--help` after
a command to see its options on standard error. For example, `fsledger status --help`
lists no repository selector because status covers all repositories. Use
`fsledger verify --help` to see the options for checking one repository.
Neither form reads the configuration.

Run these commands as a user who can read the configuration and access the repository
state. The default installation restricts access to `/etc/fsledger/fsledger.yaml` to root.

```sh
fsledger check --effective
fsledger check --recipients
fsledger doctor
fsledger status
fsledger flush --repository system
```

`check --effective` shows the resolved configuration with mail DSNs and webhook URLs
redacted. After changing an email address, run `check --recipients` separately. It
contacts each configured mail server to check the sender and recipients, then ends
the session before sending a message. Slack webhooks are listed as `not checked`.

If the mail server rejects an address and then disconnects, the command keeps
the refusals and their SMTP codes, prints `Check incomplete` and exits with
status 1. A recipient missing from that list may still be waiting for a reply.
Run the check again once the server is available.

`status` brings together repositories, detectors, scans, pending changes and Git
publication. `flush`
asynchronously requests processing of deferred Git changes; check `status` afterward
to confirm the result. A repository that fails is retried automatically while the others
keep running. Options a command does not use, such as `--repository` with `status`, are
rejected. Add `-c PATH` to commands if you use a different main configuration file.

The daemon refreshes each status file's modification time every second. If that time is
more than five seconds behind or ahead of the system clock, `status` warns and reports
`running=false`, and `fsledger_running` is 0. With a fresh file, `status` keeps the
recorded value of `running`. It reports a busy repository if the content is more than
five seconds old, as during a long reconciliation. If the content is more than five
seconds ahead, it warns about the timestamp. Check the system clock in that case.

With the `bash-completion` package, the Tab key completes the commands, their options and the
names of the repositories, which only a user that can read the configuration gets. Without the
package, or with a binary installed by hand, add `source <(fsledger completion bash)` to `~/.bashrc`.

Pressing Tab after `fsledger check --r` completes `--recipients`. With `--effective`
enabled, fsledger leaves `--recipients` out of the suggestions because the two modes
require separate commands. When `--recipients` is enabled, it leaves out `--effective`.

To complete repository names from another configuration, put `-c` and its path before
`--repository`. With the example profiles, pressing Tab after
`fsledger dedupe -c /etc/fsledger/dedupe.yaml --repository s` completes `srv`.
After the `--` separator, fsledger stops suggesting options.

To preview a report, stop the daemon and choose a repository whose catalog has
recorded a reporting period. The example `web-polling` enables reports, while `system`
leaves them disabled. The preview reads the catalog without advancing the period,
calling AI or sending email.

```sh
fsledger report preview --repository web-polling
```

Also with the daemon stopped, `outbox clear` discards every notification queued by a
repository without sending it, for example when its mail relay cannot accept them.
Automatic retries stop after 32 failed attempts, usually about a day. Longer pauses
requested by Slack can extend that period. `status` warns about the queued notification.
Restarting the daemon retries it if the notifier is unchanged.
If the mail server refuses a recipient for good, `status` warns from the first failure.
Notifications grouped in a partly sent Slack message resume together. If one exhausts
its retries, the whole group stays queued until restart.
Recorded changes stay in the catalog:

```sh
fsledger outbox clear --repository system
```

`restore` writes one or more paths from the last Git commit at or before the requested
time. Git uses the committer timestamp for this cutoff. A file edited before the cutoff
but committed later will be restored from the earlier snapshot, if present.
The command works while the daemon runs because it only
reads Git objects. Each source is a repository path (`/etc/ssh` and `etc/ssh` are
equivalent) and is restored to its original location, creating missing parent directories.
Repeated spellings of the same source are restored only once.
To restore a single source elsewhere, use `--destination /absolute/path`. A second
positional path is another source; the former `SOURCE DESTINATION` syntax must now use
`SOURCE --destination DESTINATION`. The date accepts
`YYYY-MM-DD`, `YYYY-MM-DD HH:MM[:SS]` in local time, or RFC 3339. For RFC 3339, use
two digits for the hour, a period for fractional seconds and `Z` or a numeric offset
such as `+02:00`. A date alone includes
the last second of that day in the server's time zone, even when the clock changes at
midnight. A local date or time skipped by a clock change is rejected. When the same
hour occurs twice, specify the UTC offset. In `Europe/Madrid`, for example,
`2026-10-25T02:30:00+02:00` selects the first occurrence and
`2026-10-25T02:30:00+01:00` the second.

Preview the first occurrence without writing to the destination.

```sh
sudo fsledger restore --repository system --date 2026-10-25T02:30:00+02:00 \
  --dry-run --destination /root/rescue/sshd_config /etc/ssh/sshd_config
```

With `--overwrite off` (the default) existing files are left alone. `always`
replaces them keeping their mode and owner. `newer` replaces a file or symlink only
when the chosen commit is later than the destination's modification time.
Restored files and symlinks take the commit's timestamp. Repeating the same restore
with `--overwrite newer` therefore reports `skipped` with `same modification time`
if that timestamp is unchanged. This check compares timestamps only. The contents
can still differ.

Symlinks are never followed: a destination directory that
is or lies below one is refused, and entries below a symlink or a failed directory fail.
`--dry-run` prints the plan without writing. Git records no permissions besides the executable
bit: files that did not exist are created with mode 0644 or 0755 and directories with 0755, so
restore private files, such as keys, into a directory that only root can enter and set their
mode before putting them back. Ownership, ACLs and extended attributes are not restored either.

Read the summary after a restore or a dry run. With `--overwrite off`, an existing
file of the same type counts as `skipped`. A type conflict, a missing source or an
inaccessible destination counts as `failed`. fsledger still tries the remaining
sources and exits with status 1 if any failed.

Each result occupies one line. For example, a newline in a file name appears as
`\n` and a literal backslash as `\\`, even in failure messages. These escapes
affect only the output. The restored name keeps its original bytes.

```sh
sudo fsledger restore --repository system --date "2026-10-01 09:00" /etc/ssh --destination /root/rescue/ssh
sudo fsledger restore --repository system --date 2026-10-01 /etc/ssh/sshd_config /etc/hosts
sudo fsledger restore --repository system --date 2026-10-01 --overwrite always /etc/ssh/sshd_config
```

The service logs to stderr by default. To write a log file, set `logging.file` to an
absolute path; `logging.level` accepts `debug`, `info`, `warning`, and `error`.
Rotation is external and requires a restart to reopen the file.
Configuration changes also require a service restart.

The installed manuals, `man fsledger`, `man fsledgerd`, and `man 5 fsledger.yaml`, provide
more detail on commands and options. You can also read [fsledger(1)](packaging/man/fsledger.1)
and [fsledgerd(8)](packaging/man/fsledgerd.8) in the repository.

## Integration with other tools

### Metrics

`fsledger metrics` writes the state of every repository in Prometheus text format, for example
for the textfile collector of node_exporter:

```sh
fsledger metrics > /var/lib/node_exporter/fsledger.prom.new &&
  mv /var/lib/node_exporter/fsledger.prom.new /var/lib/node_exporter/fsledger.prom
```

It reads the same snapshots as `status`, so it needs the same permissions, scans nothing and
ends in 10 seconds at most. Every metric except `fsledger_build_info` has the labels `repository`
and `type`, and none names a path, a user or a message:

| Metric | Meaning |
| --- | --- |
| `fsledger_build_info` | Always 1; `version` is the one of fsledger |
| `fsledger_running` | 1 while the daemon keeps the repository running |
| `fsledger_warnings` | Warnings that `status` shows |
| `fsledger_last_reconciliation_timestamp_seconds` | End of the last reconciliation |
| `fsledger_last_full_scan_timestamp_seconds` | End of the last scan that hashed every file |
| `fsledger_last_scan_duration_seconds` | Duration of the last scan |
| `fsledger_entries` | Entries in the inventory |
| `fsledger_pending_events` | Observed events not recorded yet |
| `fsledger_deferred_paths` | Paths whose commit is deferred |
| `fsledger_unstable_paths` | Paths left out because they kept changing |
| `fsledger_missing_sources`, `fsledger_skipped_sources` | Sources that match nothing or cannot be watched |
| `fsledger_unavailable_sources` | Sources whose filesystem disappeared |
| `fsledger_unmounted_paths` | Recorded mount points with nothing mounted |
| `fsledger_pending_notifications` | Notifications in the queue, including the next two |
| `fsledger_exhausted_notifications` | Those that stopped retrying |
| `fsledger_rejected_notifications` | Those with a recipient that the mail server refuses |
| `fsledger_notification_overflows_total` | Notifications queued above `notifications.max_pending` |
| `fsledger_last_published_timestamp_seconds` | Last publication of the Git history |
| `fsledger_publish_failed` | 1 if the last publication failed |

A repository without a snapshot, because the daemon is stopped or has not started it, only has
`fsledger_running`, with the value 0. If a snapshot is unreadable or its repository name or type
differs from the configuration, `metrics` skips that repository and writes a warning to standard
error. It fails if no repositories remain. `status` fails on the first invalid snapshot.

### MCP server

`fsledger mcp --client NAME` answers the questions of an MCP client, such as an AI assistant, over
standard input and output. It opens no port and changes nothing. The clients are in `mcp.yaml`, next
to the main configuration, and nobody is served until you add one:

```yaml
# /etc/fsledger/mcp.yaml
clients:
  viewer: {access: read}
  maintainer: {access: backup}
```

| Tool | Level | Arguments and answer |
| --- | --- | --- |
| `status` | `read` | `repository`, optional: what `fsledger status` shows |
| `check` | `read` | Whether the configuration is valid, and the sources present, missing and skipped |
| `history` | `read` | `repository`; optional `path`, `date` and `limit` (1 to 100, 20 by default) |
| `configuration` | `backup` | What `fsledger check --effective` shows, or why the configuration is not valid |

The levels are `read`, `backup`, `write` and `admin`, and each one includes the ones before it. As no
tool changes the system, `write` and `admin` give the same as `backup`. Each tool publishes its level
in `_meta`, under `io.github.inode64/access`. An unknown client, level or argument is refused, and
`mcp.yaml` is read again for every call, so removing a client there revokes it at once.

`history` lists the commits of a Git repository, the newest first, with the user and process that Linux
reported and up to 50 changed paths per commit, without file contents. `changed` counts all paths
matching the optional `path` filter, including those beyond the first 50. `date` takes the forms of
`restore --date` and includes commits whose committer timestamp is at or before that moment.
Omit it for all dates. A cutoff before
`1970-01-01T00:00:00Z` returns an error because it predates every Git commit. The answers are JSON.
Lists of more than 100 elements and texts of more than 4 KiB are cut, which `truncated: true` tells, and
an answer of more than 256 KiB is refused. A call lasts 30 seconds at most.

To find the last commit that changed a file by the end of a day, pass these arguments
to `history`. Omit `limit` to request up to 20 commits. An explicit zero is invalid.

```json
{"repository": "system", "path": "/etc/ssh/sshd_config", "date": "2026-09-05", "limit": 1}
```

The state and the configuration are readable only by root, so the server has to run as root. For
another account, authorize the complete command with its client in sudoers, or give an SSH key that
command and nothing else:

```text
assistant ALL=(root) NOPASSWD: /usr/bin/fsledger mcp --client viewer
```

```text
restrict,command="/usr/bin/fsledger mcp --client viewer" ssh-ed25519 PUBLIC_KEY viewer
```

`make install` and the packages install `/usr/share/mcp-programs/fsledger.yml`, which tells other
programs how to start this server and read the metrics. It names no server, client or level.

The names of files, users and processes come from the monitored system and can contain text written to
mislead an assistant. A client that uses a cloud service sends it the answers.

## Data protection

- **Choose what to archive before starting.** A secret that enters Git can remain
  in its history even if you exclude it later. AI redaction rules protect the provider's
  input; they do not change or encrypt archived bytes.
- **Separate contents and metadata.** Git stores contents, symlinks, and the executable
  bit; the catalog records attributes such as ownership, permissions, ACLs,
  or xattrs. Git does not preserve empty directories or all those metadata fields in its tree.
  Names Git refuses even on Linux, such as `git~1`, `.git.` or a symlink named `.gitmodules`,
  names too long for the mirror's filesystem, usually over 255 bytes, and paths of 4096 bytes
  or more stay in the catalog but are not copied to the mirror.
- **Keep sources outside managed state.** Do not edit mirrors while the daemon is running.
  Storage and runtime directories must be private and are automatically excluded from
  that instance's sources. Independent instances need shared exclusions. `.git` components
  and names starting with `.fsledger-inbound-` or `.fsledger-restore-`, the temporaries that
  fsledger itself creates in sources, are always excluded too; incoming changes cannot add them.
- **Configure exclusions for your applications.** They support recursive globs such as `**`,
  and global and repository rules are combined. An excluded directory also excludes its contents:
  a trailing slash, as in gitignore, is dropped and repeated slashes collapse, while patterns
  with `.` or `..` components are rejected because they never match. Alternatives may be absolute
  paths, as in `{/srv/a,/srv/b}/cache`. Start with the
  [example profile](examples/excludes/common.yaml) and adjust it for caches, temporary files, and secrets.
- **Protect access to the remote.** Branch restrictions control who can write,
  not who can read other branches. Use separate private repositories when you need
  to separate access to the data.

Symlinks are preserved as links and are not followed during copying.
Attribution identifies what the system could observe: it does not guarantee identifying
every process or preserving every intermediate version of concurrent writes.
The priority is to preserve the observed state without inventing an identity.

Process command lines are used only in memory for local `command_regex` filters.
Commits, catalog evidence, and notifications record the available user, PID, and executable
(or the short name of a process that has exited), without process arguments. Git failures
report exit status or cancellation without including command arguments or hook output in
status, logs, or alerts.

## License

fsledger is free software licensed under **GPL-3.0-or-later**. You can redistribute
and modify it under version 3 of the GNU General Public License or any later version.
It is distributed without warranty. See [LICENSE](LICENSE).

[gitwatch]: https://github.com/gitwatch/gitwatch
[etckeeper]: https://etckeeper.branchable.com/
[aide]: https://aide.github.io/
[achiefs-fim]: https://github.com/Achiefs/fim
[wazuh-fim]: https://documentation.wazuh.com/current/user-manual/capabilities/file-integrity/index.html
[php2shell]: https://www.aikido.dev/blog/critical-vulnerabilities-in-php-php2shell
[php-security]: https://www.php.net/archive/2026.php
