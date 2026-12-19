# The previous published release. upgrade-test.sh replaces the placeholder.
terraform {
  required_providers {
    railway = {
      source  = "jamesprnich/railway"
      version = "__PREVIOUS_VERSION__"
    }
  }
}
