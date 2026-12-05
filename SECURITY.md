# Security Policy

## Supported Versions

Only the [latest release](https://github.com/katbyte/deadcode-golangci/releases/latest) is supported — please update before reporting an issue.

## Reporting a Vulnerability

Please **do not** open a public issue for security vulnerabilities.

Instead, report privately via [GitHub's private vulnerability reporting](https://github.com/katbyte/deadcode-golangci/security/advisories/new).

I will do my best to acknowledge reports within 2 weeks and aim to release a fix or mitigation within 6 weeks for confirmed issues; timelines are best-effort.

## Scope

`deadcode-golangci` analyses Go source it is pointed at and, with `-fix`, deletes dead declarations and files from it. Issues where crafted input causes crashes or hangs in the analyzer, or where a fix writes or deletes outside the files being analysed or removes code that is still used, are particularly relevant.
