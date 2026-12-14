# No static NAT: whatever else is added on the router is deleted.
resource "cr1000_static_nat" "this" {
  rules = []
}

# Or rules, mapping a public address to a LAN device, wholly or for some
# services and ports only:
resource "cr1000_static_nat" "mapped" {
  rules = [
    { internal_address = "192.168.1.20", public_address = "203.0.113.9", port_forwarding = false },
    {
      internal_address = "192.168.1.21"
      public_address   = "203.0.113.10"
      port_forwarding  = true
      services         = ["HTTPS"]
      tcp_ports        = ["8000-8010"]
      udp_ports        = ["5000"]
    },
  ]
}
