// Runs the UI's .tsx files under Node, which strips types but not JSX, and
// lets main.ts load a new copy after an edit: a "?v=N" on a file is passed on
// to the files of this project it imports, so none comes from the old copy.
import { readFileSync } from "node:fs"
import { registerHooks } from "node:module"
import { fileURLToPath } from "node:url"
import ts from "typescript"

registerHooks({
  resolve(specifier, context, next) {
    const r = next(specifier, context)
    const v = context.parentURL && new URL(context.parentURL).searchParams.get("v")
    if (!v || !specifier.startsWith(".") || !r.url.startsWith("file:")) return r
    const url = new URL(r.url)
    url.searchParams.set("v", v)
    return { ...r, url: url.href }
  },
  load(url, context, next) {
    if (!url.startsWith("file:") || !new URL(url).pathname.endsWith(".tsx")) return next(url, context)
    const fileName = fileURLToPath(url)
    const { outputText, diagnostics } = ts.transpileModule(readFileSync(fileName, "utf8"), {
      fileName,
      reportDiagnostics: true,
      compilerOptions: {
        target: ts.ScriptTarget.ESNext,
        module: ts.ModuleKind.ESNext,
        jsx: ts.JsxEmit.ReactJSX,
        jsxImportSource: "@opentui/react",
        verbatimModuleSyntax: true,
        inlineSourceMap: true,
      },
    })
    const bad = diagnostics?.[0]
    if (bad) {
      const at = bad.file && bad.start !== undefined ? bad.file.getLineAndCharacterOfPosition(bad.start).line + 1 : 0
      throw new SyntaxError(`${fileName}:${at}: ${ts.flattenDiagnosticMessageText(bad.messageText, "\n")}`)
    }
    return { format: "module", source: outputText, shortCircuit: true }
  },
})
