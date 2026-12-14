resource "cr1000_firewall" "this" {
  ipv4_security_level          = "normal"
  ipv6_security_level          = "normal"
  outbound_set_top_box_traffic = false
  sip_alg                      = false
}
