# Security Policy

## Reporting a vulnerability

Do not open a public GitHub issue for a security vulnerability.

Report it privately through GitHub's private vulnerability reporting: open the repository's **Security** tab, choose **Advisories**, then **Report a vulnerability**.

Include the affected version or commit, the impact, and steps or a proof of concept to reproduce it, if you have them.

## Scope

hive-operator runs Kubernetes controllers that manage fleet credentials and release scheduling. In the hive namespaces, its permissions include pod exec, Secret reads, and ConfigMap, CronJob and Deployment writes. Outside those namespaces, it can read Nodes, read and update its own `hive.tunaos.org` resources, write events in `default`, and keep its leader-election lease in `hive-system`. [Where the operator has authority](README.md#where-the-operator-has-authority) in the README lists each grant and the manifest that holds it. [DESIGN.md](DESIGN.md) explains why usage collection runs as a read-only sidecar without credentials.

Report findings in the operator code, its manifests, and the published images (`ghcr.io/tuna-os/hive-operator` and `ghcr.io/tuna-os/hive-operator/hive-usage`).

Out of scope:

- Vulnerabilities in upstream Kubernetes, client-go, or the Go standard library. Report those to their maintainers.
- Issues in the Hive fleet infrastructure unless the operator is the attack vector.
