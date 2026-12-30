import assert from "node:assert/strict"

export async function testForms(browser, css) {
  const bundle = await Bun.build({
    entrypoints: ["tests/browser/forms.jsx"],
    format: "iife",
    define: { "process.env": "{}", "process.env.NODE_ENV": '"production"' },
    plugins: [
      {
        name: "form-actions",
        setup(build) {
          build.onLoad(
            { filter: /\/features\/(oauth|applications|sandboxes)\/actions\.ts$/ },
            () => ({
              loader: "js",
              contents: `
                export async function approveConsentAction() { return { key: "test-only" } }
                export function delegationWorkspaceAction() {}
                export function denyDeviceConsentAction() {}
                export function rotateAPIKeyAction() {}
                export function revokeAPIKeyAction() {}
                export function saveSandboxAction() {}
              `,
            })
          )
        },
      },
    ],
  })
  const page = await browser.newPage()
  try {
    const errors = []
    page.on("pageerror", (error) => errors.push(error))
    await page.route("https://fixture.test/**", (route) =>
      route.fulfill({ contentType: "text/html", body: "<!doctype html><main></main>" })
    )
    await page.goto("https://fixture.test/")
    await page.addStyleTag({ content: css })
    await page.addScriptTag({ content: await bundle.outputs[0].text() })
    const name = page.getByPlaceholder("my-sandbox")
    await name.fill("draft")
    assert.equal(
      await page.locator("main .animate-in").count(),
      0,
      "Wizard slides in while opening"
    )
    const toggle = page.getByText("Toggle route")
    await toggle.click()
    await name.waitFor({ state: "hidden" })
    await toggle.click()
    assert.equal(await name.inputValue(), "draft")
    await page.getByText("New visit").click()
    assert.equal(await name.inputValue(), "")
    const create = page.getByRole("button", { name: "Create API key" })
    const done = page.getByRole("button", { name: "Done" })
    for (const close of ["done", "navigate"]) {
      assert.equal(await create.isDisabled(), true, "Previous model selection carried over")
      await page.getByText("Select models").click()
      await page.getByText("Demo model", { exact: true }).click()
      await page.keyboard.press("Escape")
      await create.click()
      await done.waitFor()
      if (close === "done") await done.click()
      else await toggle.evaluate((button) => button.click())
      await name.waitFor({ state: "hidden" })
      await toggle.click()
      await name.waitFor()
      assert.equal(await done.isVisible(), false, "Previous API key was shown again")
      await page.getByText("New visit").click()
    }
    assert.deepEqual(errors, [])
    console.log("Wizard and API key state passed across cached and fresh visits")
  } finally {
    await page.close()
  }
}
