# No port triggering: whatever else is added on the router is deleted.
resource "cr1000_port_triggers" "this" {
  rules = []
}

# Or rules:
resource "cr1000_port_triggers" "voice" {
  rules = [
    { name = "Voice", protocol = "udp", trigger_ports = "5060", forward_ports = "10000-10100" },
  ]
}
