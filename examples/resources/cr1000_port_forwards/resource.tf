# No port forwarding: whatever else is added on the router is deleted.
resource "cr1000_port_forwards" "this" {
  rules = []
}

# Or rules on typed ports, or on a named service:
resource "cr1000_port_forwards" "web" {
  rules = [
    { name = "HTTPS", protocol = "both", ports = ["443"], internal_address = "192.168.1.10" },
    { name = "Game", protocol = "udp", ports = ["27015-27030"], internal_address = "192.168.1.11", schedule = "Evenings" },
    { name = "Alt web", protocol = "tcp", ports = ["8443"], internal_address = "192.168.1.10", forward_port = 443 },
    { service = "Pelican", internal_address = "192.168.1.12", enabled = false },
  ]
}
