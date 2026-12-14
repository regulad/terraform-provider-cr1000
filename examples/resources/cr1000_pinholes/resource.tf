# No pinholes: whatever else is added on the router is deleted.
resource "cr1000_pinholes" "this" {
  rules = []
}

# Or pinholes, to an internal host's IPv6 address:
resource "cr1000_pinholes" "web" {
  rules = [
    { internal_address = "2001:db8::10", protocol = "both", ports = ["443"] },
    { internal_address = "2001:db8::10", external_host = "2001:db8:1::1", protocol = "tcp", ports = ["22"] },
    { internal_address = "2001:db8::11", external_host = "example.com", service = "Pelican" },
  ]
}
