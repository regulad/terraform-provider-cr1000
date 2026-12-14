resource "cr1000_routing" "this" {
  # Every static route: one the configuration doesn't name is removed.
  ipv4_routes = [
    { destination = "10.10.0.0/16", gateway = "192.168.1.2", metric = 1 },
  ]
  ipv6_routes = [
    { destination = "fd00:10::/48", gateway = "fe80::2", metric = 1 },
  ]

  # IGMP on every interface but MoCA.
  igmp_interfaces = ["ethernet", "wifi_2_4ghz", "wifi_5ghz", "wifi_6ghz"]
}
