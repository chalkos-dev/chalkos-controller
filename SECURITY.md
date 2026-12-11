# Security policy

This file says which releases of chalkos-controller receive security fixes, how to report a
vulnerability, and what the maintainers do with a report. chalkos-controller manages clusters of
[chalkos](https://github.com/chalkos-dev/chalkos), whose [security
policy](https://github.com/chalkos-dev/chalkos/blob/main/SECURITY.md) covers chalkos itself.

## Supported versions

Before 1.0, the project supports the latest release alone. A fix ships in a new release and on
`main`; earlier releases receive none, so upgrade to the release that fixes a vulnerability.

| Version | Supported |
| --- | --- |
| Latest release | Yes |
| Earlier releases | No |

## Report a vulnerability

Report a vulnerability privately through GitHub's private vulnerability reporting: open [a new
report](https://github.com/chalkos-dev/chalkos-controller/security/advisories/new), or select Report a
vulnerability on the repository's Security tab. Only the maintainers and the reporter see the
report. Never report a vulnerability in a public issue, pull request or discussion.

A useful report names:

- the release, image or commit that has the vulnerability
- the component of the controller
- the steps that reproduce it, with the cluster's resources that show it where possible
- what an attacker gains, and from where: the network, a node, the Kubernetes cluster or a
  workstation

## What happens after a report

The maintainers aim to:

1. acknowledge the report within 7 days
2. assess it within 14 days: whether it is a vulnerability in chalkos-controller, how severe it is, and
   which releases it affects
3. release a fix and disclose the vulnerability in coordination with the reporter, normally
   within 90 days of the report

The report's private advisory carries the discussion, and the reporter hears of each step there.
A vulnerability that is already public or exploited gets a fix sooner. The maintainers publish a
GitHub Security Advisory with the release that fixes the vulnerability, credit the reporter
unless they decline, and request a CVE for it when the vulnerability warrants one.

## Scope

The policy covers the code of this repository: the `chalkos-controller` program and how it is
built and deployed.

A vulnerability in chalkos belongs to chalkos's policy, and one in an upstream component, such as
Kubernetes, a nixpkgs package or a Go module, to its upstream project: report it there too.
chalkos-controller ships the fix in a release once chalkos, nixpkgs or the module has it. How
chalkos-controller uses or exposes an upstream component is in scope.
