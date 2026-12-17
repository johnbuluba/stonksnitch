# Security

stonksnitch holds keys to broker accounts and a copy of what those accounts
contain. Please report anything that could expose either.

## Reporting

Use **Security → Report a vulnerability** on the GitHub repository (a
private report to the maintainer). Please do not open a public issue for
it, and do not include real keys, tokens or account data in a report.

You can expect an answer within a week. A fix is released as a new version;
only the latest release is supported.

## What counts

- a request to a broker that is not a read, or a way to make the service
  send one;
- a secret appearing in a log line, a stored error, an API answer or the
  status page;
- reading money figures or stored broker answers without the right token;
- a file or broker answer that makes the service crash, hang or use
  unbounded memory.

## What the project promises

See the [safety model](https://johnbuluba.github.io/stonksnitch/operations/security/): requests are checked against
a short list of reading endpoints before they are sent, stored answers are
never changed, and secrets come only from the environment. Keys you give it
should themselves be read-only; the [documentation](https://johnbuluba.github.io/stonksnitch/brokers/)
says how to create them.

## Checking what you run

Released images and charts are signed by the release workflow, without a
stored key; the [documentation](https://johnbuluba.github.io/stonksnitch/operations/upgrading/#checking-a-release) has the
commands.
