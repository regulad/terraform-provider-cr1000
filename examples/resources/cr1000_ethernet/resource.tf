resource "cr1000_ethernet" "this" {
  mtu_mode = "manual"
  mtu      = 1500

  wan_port_speed      = "auto"
  lan_10ge_port_speed = "auto"
  lan_port_1_speed    = "1000_full"
  lan_port_2_speed    = "auto"
}
