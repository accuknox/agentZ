import assert from "node:assert/strict"
import { test } from "node:test"
import { sandboxAllowedHostSchema } from "./sandbox"
import { secretHostSchema } from "./secrets"

test("sandbox hosts the gateway would reject fail where the user typed them", () => {
  for (const host of [
    "169.254.169.254/32",
    "localhost",
    "kubernetes.default.svc",
    "api.svc.cluster.local",
    "*.com",
    "intranet",
    "10.0.0.0/8",
    "192.168.1.0/24",
    "0.0.0.0/8",
    "224.0.0.0/4",
  ]) {
    assert.equal(sandboxAllowedHostSchema.safeParse(host).success, false, host)
  }
})

test("public sandbox hosts are canonicalized", () => {
  assert.equal(sandboxAllowedHostSchema.parse(" API.GitHub.com "), "api.github.com")
  assert.equal(sandboxAllowedHostSchema.parse("**.github.com"), "**.github.com")
  assert.equal(sandboxAllowedHostSchema.parse("203.0.113.0/24"), "203.0.113.0/24")
  assert.equal(sandboxAllowedHostSchema.parse("0.0.0.0/0"), "0.0.0.0/0")
  assert.equal(sandboxAllowedHostSchema.parse("::/0"), "::/0")
  assert.equal(sandboxAllowedHostSchema.parse("0.0.0.0/1"), "0.0.0.0/1")
})

test("secret hosts follow the sandbox host rules, including bare addresses", () => {
  for (const host of [
    "169.254.169.254",
    "0.0.0.0/1",
    "0.0.0.0/0",
    "localhost",
    "kubernetes.default.svc",
    "*.com",
  ]) {
    assert.equal(secretHostSchema.safeParse(host).success, false, host)
  }
  assert.equal(secretHostSchema.parse("203.0.113.7"), "203.0.113.7")
  assert.equal(secretHostSchema.parse("api.github.com"), "api.github.com")
})
