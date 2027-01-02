import assert from "node:assert/strict"
import { test } from "node:test"
import {
  customerLoginFormInputSchema,
  loginFormInputSchema,
  replaceLoginFormInputSchema,
} from "./secrets"

const login = { key: "GITHUB", website: "github.com", username: " me ", password: " p " }
const website = (value: string, schema = loginFormInputSchema) =>
  schema.safeParse({ ...login, website: value }).data?.website

test("a login keeps one exact website", () => {
  assert.equal(website("https://Accounts.Example.com/login?next=/"), "accounts.example.com")
  assert.equal(website(" github.com "), "github.com")
  for (const bad of [
    "",
    "http://example.com",
    "*.example.com",
    "**.example.com",
    "https://example.com:8443",
    "localhost",
    "10.0.0.4",
    "not a site",
  ])
    assert.equal(website(bad), undefined, bad)
  assert.equal(website("10.0.0.4", customerLoginFormInputSchema), "10.0.0.4")
})

test("a password is never trimmed", () => {
  for (const schema of [loginFormInputSchema, replaceLoginFormInputSchema]) {
    const { username, password } = schema.parse(login)
    assert.deepEqual([username, password], ["me", " p "])
  }
  assert.equal(loginFormInputSchema.safeParse({ ...login, password: "" }).success, false)
})
