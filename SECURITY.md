# Security policy

English · [한국어](SECURITY.ko.md)

## Supported versions

Only the [latest release](https://github.com/yakisoba0728/Runquill/releases/latest) receives security fixes. Upgrade to it before you report a problem, and check whether it still occurs there. See [operations](docs/operations.md) for upgrade steps.

## Report a vulnerability

Report vulnerabilities privately through GitHub Security Advisories. On the repository's **Security** tab, choose **Report a vulnerability**, or open [a new advisory](https://github.com/yakisoba0728/Runquill/security/advisories/new) directly. Do not open a public issue, discussion or pull request for a security problem.

Include the Runquill version, how the manager and its runners are deployed (Docker, workers or K3s), the steps that reproduce the problem and its impact. Remove App private keys, webhook secrets, panel tokens, setup links and other credentials from logs before you attach them.

We will reply in the advisory, agree on a fix and a release, and credit you in the advisory unless you prefer not to be named.
