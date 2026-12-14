# No schedule rules: whatever else is added on the router is deleted.
resource "cr1000_schedules" "this" {
  rules = {}
}

# Or rules, by name:
resource "cr1000_schedules" "bedtime" {
  rules = {
    Bedtime = {
      active = true
      periods = [
        { days = ["Sun", "Mon", "Tue", "Wed", "Thu"], start = "21:00", end = "07:00" },
      ]
    }
  }
}
