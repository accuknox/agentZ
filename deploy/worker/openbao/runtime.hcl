# Role agentz-runtime, bound to the worker's runtime ServiceAccount. It stores
# credentials and holds the keys that decrypt them. Give it to nothing else.
path "kv/data/+/*" {
  capabilities = ["create", "read", "update"]
}

path "kv/destroy/+/*" {
  capabilities = ["update"]
}

# Expires abandoned sign-ins and keeps no earlier versions of them.
path "kv/metadata/+/oauth-flows/*" {
  capabilities = ["create", "update"]
}
