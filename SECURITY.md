# Security Policy

## Reporting a vulnerability

Do not open a public GitHub issue for a security vulnerability.

Report it privately through GitHub's private vulnerability reporting: open the repository's **Security** tab, choose **Advisories**, then **Report a vulnerability**.

Do not report through public issues, pull requests, discussions, or bot threads.

Include the affected version or commit, the impact, and steps or a proof of concept to reproduce it, if you have them.

## Supported versions

Only the `main` branch and the latest published image receive security fixes.

## Response

We acknowledge reports within 7 days. Fixes and disclosure are coordinated through GitHub Security Advisories.

## Redact sensitive data

Before sending logs, manifests, or output, remove tokens and API keys, shared auth state, kubeconfigs, and provider usage data.

## Scope

hive-operator runs Kubernetes controllers with cluster-level access and manages fleet credentials and release scheduling. Report findings in the operator code, its manifests, and the published images (`ghcr.io/tuna-os/hive-operator` and `ghcr.io/tuna-os/hive-operator/hive-usage`). See [DESIGN.md](DESIGN.md) for the security model of each controller.

Out of scope:

- Vulnerabilities in upstream Kubernetes, client-go, or the Go standard library. Report those to their maintainers.
- Issues in the Hive fleet infrastructure unless the operator is the attack vector.
