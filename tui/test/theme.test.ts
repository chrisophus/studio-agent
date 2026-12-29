import { test } from "node:test"
import assert from "node:assert/strict"
import { color, markdownStyles, palette, setMode } from "../src/ui/theme.ts"

test("text with no colour of its own is the terminal's text colour, in every mode", () => {
  for (const mode of ["dark", "light", null] as const) {
    setMode(mode)
    assert.equal(color.text.intent, "default")
    assert.equal(markdownStyles().default.fg, color.text)
  }
})

test("a light terminal gets its own colours, and an unknown one no background of ours", () => {
  setMode("light")
  assert.equal(color.userBg, palette("light").userBg)
  assert.notEqual(color.userBg, palette("dark").userBg)
  assert.notEqual(color.dim, palette("dark").dim)
  assert.equal(color.cursor, "#24292f") // dark, on a light screen
  setMode(null)
  assert.equal(color.userBg, undefined)
  setMode("dark")
  assert.equal(color.userBg, palette("dark").userBg)
})
