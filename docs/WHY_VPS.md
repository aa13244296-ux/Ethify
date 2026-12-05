# Why Splixo does not require a VPS

Splixo currently operates locally. It manages downloads and network
interfaces on the user's computer; it does not connect through a Splixo relay
or require a hosted server.

A local router can choose among the internet connections already available
to the computer. It cannot change an ISP's upstream routing after traffic
leaves the local network, and it cannot guarantee lower latency or higher
throughput. A remote server would add a separate network hop and is not part
of this project.

For supported HTTP downloads, Splixo can request separate byte ranges over
multiple adapters when the origin supports ranges and each selected link can
reach it. The system-wide router distributes separate flows; it does not
combine one existing connection's bandwidth.

See [Architecture](ARCHITECTURE.md) for the local data paths and the
[README](../README.md) for current capabilities and limitations.
