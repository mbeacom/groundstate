terraform {
  cloud {
    organization = "contoso"
    workspaces {
      name = "app"
    }
  }
}

data "terraform_remote_state" "net" {
  backend = "remote"
  config = {
    organization = "contoso"
    workspaces = {
      name = "network"
    }
  }
}

data "tfe_outputs" "shared" {
  organization = "contoso"
  workspace    = "shared"
}
