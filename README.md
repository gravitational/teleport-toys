# teleport-toys
Small projects and experiments from the Teleport team. (not officially supported, use at your own risk)

## Projects

- [`beams-vscode`](beams-vscode/) — VS Code extension to manage and connect to Teleport Beams: create, monitor, and SSH into ephemeral agentic runtimes.
- [`beams-slack-plugin`](beams-slack-plugin/) — Slack bot that does work in Teleport Beams as the person who asked: coding agents, quick answers, and beam management.
- [`beamsig`](beamsig/) — Signs every commit an agent makes in a Teleport Beam with that Beam's own certificate, so anyone can later verify which Beam produced it. Includes a browser extension that shows beam signatures on GitHub.
- [`beams-data-clean-room`](beams-data-clean-room/) — People-data clean room on Teleport Beams: computes org-health metrics and Claude-written insights in a disposable Beam, and releases only what passes a privacy gate.
- [`beambot`](beambot/) — Let an AI agent drive a real PiCar-X robot car from a Teleport Beam, through Teleport-protected MCP tools, with RBAC on every tool, an emergency stop that latches on the robot, and an audit log. Simulator included.
- [`beams-oncall`](beams-oncall/) — Investigate Kubernetes alerts with Beams and review proposed fixes through Teleport Access Requests.
- [`beams-slack-sre-stock`](beams-slack-sre-stock/) — Handle a Kubernetes alert with stock Teleport parts and no custom code. Alertmanager posts it to Slack with commands to paste, a model investigates in a read-only beam, and the fix runs after a reviewer approves it with Teleport's Slack access plugin.
