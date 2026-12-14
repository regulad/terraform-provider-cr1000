# Both DMZs off.
resource "cr1000_dmz" "this" {
  ipv4_enabled = false
  ipv6_enabled = false
}

# Or an IPv4 DMZ host:
resource "cr1000_dmz" "game_console" {
  ipv4_enabled = true
  ipv4_host    = "192.168.1.50"
  ipv6_enabled = false
}
