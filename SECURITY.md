# Security policy

## Reporting a vulnerability

**Don't open a public issue, discussion or pull request for a security problem.**

Report it privately through GitHub: on the repository's **Security** tab, choose **Report a vulnerability** (https://github.com/tantiliumlabs/cloudrunner/security/advisories/new).

If you can't use GitHub, email **security@tantilium.cloud** instead.

Please include:

- the affected component (service, controller or agent) and version or commit;
- what an attacker can do, and under what conditions;
- steps to reproduce, or a proof of concept;
- any suggested fix.

## What to expect

| Step | Target |
|---|---|
| Acknowledge your report | within 3 working days |
| Initial assessment and severity | within 10 working days |
| Fix released for critical and high severity | within 90 days, usually much sooner |

We will keep you informed, agree a disclosure date with you, and credit you in the advisory unless you prefer not to be named. We publish fixes as GitHub security advisories with a CVE where one applies.

Please give us a reasonable time to fix the problem before you disclose it publicly, and don't access, modify or delete other people's data while testing.

## Supported versions

Until version 1.0, only the latest minor release receives security fixes. After 1.0, the two most recent minor releases are supported.

## Scope

In scope: the code in this repository and the container images and Helm chart built from it.

Out of scope: vulnerabilities in third-party dependencies that are already public (report them upstream; we track them with automated scanning), and findings that need an already-compromised cluster administrator account.
