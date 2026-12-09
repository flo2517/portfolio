terraform {
  required_version = ">= 1.6"
  required_providers {
    openstack = {
      source  = "terraform-provider-openstack/openstack"
      version = "~> 3.0"
    }
  }
}

# Identifiants lus depuis l'environnement (source ~/.config/portfolio/openrc.sh) :
# OS_AUTH_URL, OS_USERNAME, OS_PASSWORD, OS_PROJECT_ID, OS_REGION_NAME... jamais dans Git.
provider "openstack" {}
