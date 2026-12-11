# Security policy

pagerlite pages people when production breaks, so a flaw in it can mean a missed page,
a leaked phone number or secret, or someone else acking your incidents. Reports are
welcome.

## Reporting a vulnerability

Please report privately, not in a public issue or pull request:

1. Open the repository's **Security** tab and choose **Report a vulnerability**
   (GitHub private vulnerability reporting).
2. Say which version you ran (`pagerlite version`), what an attacker can do, and how to
   reproduce it. Leave out real phone numbers, tokens and alert contents.

The report stays private between you and the maintainers until a fix is released. The
fix ships as a patch release on every supported line, and the advisory credits you
unless you ask otherwise.

## Supported versions

The two newest minor lines get security fixes as patch releases (for example 0.2.x and
0.1.x). Older versions stay downloadable but get no fixes. See
[RELEASING.md](RELEASING.md#versions).

## What counts

Anything that breaks the security rules in [DESIGN.md](DESIGN.md#security) and
[AGENTS.md](AGENTS.md) (rule 5), for example: acking or resolving without a valid token
or signature, a state change from a GET on an ack link, an SSRF through the `http`
channel, shell injection through the `exec` channel, a secret, token or phone number in
the logs or database, or a way to make pagerlite drop a page.

These are known, documented trade-offs rather than vulnerabilities: CloudWatch SNS
messages are authenticated by the URL token, not by SNS signatures; Exotel callbacks are
unsigned and rely on the unguessable token in the URL; the database is not encrypted at
the column level (use an encrypted disk). A way to get around one of these anyway is
still worth reporting.
