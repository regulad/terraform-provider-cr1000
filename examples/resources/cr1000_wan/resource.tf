resource "cr1000_wan" "this" {
  mtu_mode                     = "automatic"
  ipv4_mode                    = "dhcp"
  subnet_mask_override_enabled = false
  firewall_enabled             = true

  dns_mode    = "manual"
  dns_servers = ["192.0.2.53", "192.0.2.54"]
}
