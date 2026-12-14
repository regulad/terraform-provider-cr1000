resource "cr1000_lan" "this" {
  ip_address  = "192.168.1.1"
  subnet_mask = "255.255.255.0"
  mtu_mode    = "automatic"
  bridge_mode = false
}
