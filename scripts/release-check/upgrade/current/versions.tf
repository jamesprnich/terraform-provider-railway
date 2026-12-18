# The provider built from the commit under test, installed through a
# development override, so no version constraint applies.
terraform {
  required_providers {
    railway = {
      source = "jamesprnich/railway"
    }
  }
}
