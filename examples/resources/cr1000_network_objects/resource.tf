# No named network objects: whatever else is added on the router is deleted.
resource "cr1000_network_objects" "this" {
  objects = {}
}

# Or objects, by name:
resource "cr1000_network_objects" "kids" {
  objects = {
    Kids = {
      items = [
        { ip_range = { from = "192.168.1.100", to = "192.168.1.119" } },
        { mac_address = "AA:BB:CC:DD:EE:FF" },
        { host_name = "tablet" },
      ]
    }
  }
}
