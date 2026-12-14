resource "cr1000_dhcp" "this" {
  enabled       = true
  start_address = "192.168.1.2"
  end_address   = "192.168.1.99"
  wins_server   = "0.0.0.0"
  lease_minutes = 1440
}
