# Security Policy

## Supported Versions

Security fixes are released on the latest minor version on `main`.

## Reporting a Vulnerability

Please report suspected vulnerabilities privately through GitHub's [Private Vulnerability Reporting](https://github.com/greatliontech/protoc-go/security/advisories/new) rather than opening a public issue.

Include:

- The affected package (`token`, `cst`, `syntax`, `format`, `source`, `source/hostfs`, `edition`, `descriptor`, `compile`, `workspace`, or `plugin`) and attack surface.
- Minimal reproduction input (`.proto` source, wire payload, plugin request or response, or hostfs path configuration) or a failing test case.
- Observed impact, such as panic, stack exhaustion, unbounded CPU or memory amplification, symlink or root-confinement escape in `source/hostfs`, or global registry mutation.

We will acknowledge reports and coordinate a fix and disclosure timeline promptly.
