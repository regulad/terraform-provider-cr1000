resource "cr1000_wifi_radio" "this" {
  band_24ghz = {
    enabled = true
    channel = "auto"
    width   = "20/40"
    mode    = "compatibility"
  }
  band_5ghz = {
    enabled = true
    channel = "36"
    width   = "160"
  }
  band_6ghz = {
    enabled  = true
    channel  = "auto"
    mtu_mode = "manual"
    mtu      = 1400
  }
  keep_channel = true
  dfs_channels = false
}
