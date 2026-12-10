# Security Policy

## Reporting a vulnerability

If you discover a security vulnerability in weft, please report it responsibly. **Do not open a public GitHub issue for security vulnerabilities.**

Instead, please email security concerns to: **security@wefthq.com**

Include the following in your report:
- A description of the vulnerability
- Steps to reproduce the issue
- The potential impact
- Any suggested fixes (optional)

## Response timeline

- **Acknowledgment**: We will acknowledge receipt of your report within 48 hours.
- **Assessment**: We will provide an initial assessment within 5 business days.
- **Resolution**: We aim to release a fix within 30 days of confirming the vulnerability, depending on complexity.

## Supported versions

Security updates are provided for the latest release only.

| Version | Supported |
| ------- | --------- |
| Latest  | Yes       |
| Older   | No        |

## Disclosure policy

- We follow coordinated disclosure. We will work with you to understand and address the issue before any public disclosure.
- We will credit reporters in the release notes (unless you prefer to remain anonymous).

## Scope

This policy covers the weft codebase hosted at [wefthq.dev/weft](https://wefthq.dev/weft). It does not cover third-party dependencies, though we will coordinate with upstream maintainers if a vulnerability is found in a dependency.

## Security best practices for users

- Keep weft updated to the latest version.
- Store your weft database file (`.weft/sdlc.db` in your project root, or the path set via `WEFT_DB`) with appropriate file permissions. The database contains your project data and is stored locally.
- Review the permissions of any MCP client that connects to the weft server.
