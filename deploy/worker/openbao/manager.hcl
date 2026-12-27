# Added to the manager's policy on this cluster. It retires credentials that
# are no longer used: it can replace and destroy their values, not read them.

path "kv/data/+/agent-secrets/*" {
  capabilities = ["update"]
}

path "kv/metadata/+/agent-secrets/*" {
  capabilities = ["read"]
}

path "kv/destroy/+/agent-secrets/*" {
  capabilities = ["update"]
}

path "kv/data/+/mcp-connections/*" {
  capabilities = ["update"]
}

path "kv/metadata/+/mcp-connections/*" {
  capabilities = ["read"]
}

path "kv/destroy/+/mcp-connections/*" {
  capabilities = ["update"]
}

path "kv/data/+/guardrail-connections/*" {
  capabilities = ["update"]
}

path "kv/metadata/+/guardrail-connections/*" {
  capabilities = ["read"]
}

path "kv/destroy/+/guardrail-connections/*" {
  capabilities = ["update"]
}

path "kv/data/+/inference-providers/*" {
  capabilities = ["update"]
}

path "kv/metadata/+/inference-providers/*" {
  capabilities = ["read"]
}

path "kv/destroy/+/inference-providers/*" {
  capabilities = ["update"]
}

path "kv/data/+/inference-subscriptions/*" {
  capabilities = ["update"]
}

path "kv/metadata/+/inference-subscriptions/*" {
  capabilities = ["read"]
}

path "kv/destroy/+/inference-subscriptions/*" {
  capabilities = ["update"]
}
