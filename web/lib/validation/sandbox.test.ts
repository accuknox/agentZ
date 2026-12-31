import assert from "node:assert/strict"
import { test } from "node:test"
import { privateAllowedHostSchema, sandboxAllowedHostSchema } from "./sandbox"
import { customerSecretHostSchema, secretHostSchema } from "./secrets"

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

test("only customer clusters accept private destinations", () => {
  const hosts = {
    "llm.corp.internal": [true, true],
    "10.20.0.0/16": [false, true],
    "api.team.svc.cluster.local": [false, true],
    "*.team.svc.cluster.local": [false, false],
    "api.team.svc": [false, false],
    "169.254.169.254/32": [false, false],
    "127.0.0.0/8": [false, false],
    localhost: [false, false],
  }
  for (const [host, [hosted, customer]] of Object.entries(hosts)) {
    assert.equal(sandboxAllowedHostSchema.safeParse(host).success, hosted, `Hosted ${host}`)
    assert.equal(privateAllowedHostSchema.safeParse(host).success, customer, `customer ${host}`)
  }
})

test("only a customer cluster can send secrets to its private network", () => {
  for (const host of ["10.0.0.4", "10.20.0.0/16", "192.168.1.1"]) {
    assert.equal(secretHostSchema.safeParse(host).success, false, host)
    assert.equal(customerSecretHostSchema.parse(host), host)
  }
  for (const host of ["0.0.0.0/0", "10.0.0.0/7", "169.254.169.254", "api.team.svc.cluster.local"]) {
    assert.equal(customerSecretHostSchema.safeParse(host).success, false, host)
  }
})
