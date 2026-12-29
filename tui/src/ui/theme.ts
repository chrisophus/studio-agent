export const color = {
  dim: "#7f848e",
  rule: "#3e4451",
  accent: "#61afef",
  ok: "#98c379",
  bad: "#e06c75",
  warn: "#e5c07b",
  userBg: "#2c313a",
  work: "#ff8700",
}

export const markdownStyles = {
  default: {},
  "markup.heading": { fg: color.accent, bold: true },
  "markup.strong": { bold: true },
  "markup.italic": { italic: true },
  "markup.raw": { fg: color.ok },
  "markup.link": { fg: color.accent, underline: true },
  "markup.link.url": { fg: color.accent, underline: true },
  "markup.list": { fg: color.accent },
  "markup.quote": { fg: color.dim },
  comment: { fg: color.dim },
  string: { fg: color.ok },
  number: { fg: color.warn },
  keyword: { fg: "#c678dd" },
  function: { fg: color.accent },
}
