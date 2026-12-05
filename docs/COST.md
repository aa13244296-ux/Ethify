# Cost and network usage

Splixo is open-source desktop software and does not require a Splixo account,
subscription, VPS, relay, or hosted control plane.

The client uses the user's own internet connections. Their ISP, mobile
provider, or destination service may apply its usual data caps, fees, or
policies. Multi-adapter downloads can increase aggregate data transferred
because separate byte ranges are fetched concurrently; the total file content
is still determined by the requested download.

Splixo does not promise that routing traffic locally will reduce latency or
cost. See [Why Splixo does not require a VPS](WHY_VPS.md) and
[Architecture](ARCHITECTURE.md).
