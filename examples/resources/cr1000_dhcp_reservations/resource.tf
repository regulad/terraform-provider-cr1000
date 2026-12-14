# Every reservation: one the configuration doesn't name is removed.
resource "cr1000_dhcp_reservations" "this" {
  reservations = [
    { mac = "AA:BB:CC:DD:EE:01", address = "192.168.1.20", host_name = "nas" },
    { mac = "AA:BB:CC:DD:EE:02", address = "192.168.1.21", host_name = "printer" },
  ]
}
