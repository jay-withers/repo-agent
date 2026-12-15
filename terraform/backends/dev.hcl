# Not secret: the state container is protected by Azure RBAC, not by keeping its name private.
resource_group_name  = "rg-tfstate-shared"
storage_account_name = "sttfsharedjw2"
container_name       = "repo-agent"
key                  = "dev.terraform.tfstate"

use_oidc         = true
use_azuread_auth = true
