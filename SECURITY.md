# Security Reports

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Private Channel

Use **Security → Report a vulnerability** on this repository on GitHub. Send the report privately to the maintainers. Avoid public issues, pull requests and discussions for sensitive reports.

Include the output of `sq version`, operating system, affected role, expected behavior, observed behavior and the smallest safe example you can share. Remove code you cannot share, model files, keys, tokens and identifying paths from logs. Never attach a real job directory.

See [Local Protection](docs/security.md) for assumptions and known limits. A wrong model answer alone is a quality issue. A failure to keep data or processes within the documented boundaries belongs in a private report.
