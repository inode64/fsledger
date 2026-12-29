# Security policy

fsledger runs as root and keeps copies of the files that it watches, so reports about it are welcome and come first.

## Reporting a vulnerability

Report it in private with [Report a vulnerability](https://github.com/inode64/fsledger/security/advisories/new), in the
Security tab of the repository, and not in a public issue. Include the version (`fsledger --version`), the part of the
configuration that matters without its credentials, and the steps to reproduce it.

You will get an answer there, and the credit in the advisory if you want it.

## Supported versions

Fixes go into the latest release. There are no maintenance branches for older ones.

## What counts

- A user without privileges who can read what fsledger recorded, make it write or restore a file outside of the chosen
  destination, run a command, or hide a change from it without being root.
- A secret that ends up in a log, an alert, the output of a command, or the answer of the MCP server.

Root can stop fsledger and rewrite its history on the same machine. That is a limit of every monitor that runs on the
machine it watches, and the README explains how to [keep evidence on another
one](README.md#make-monitoring-useful-before-an-incident).
