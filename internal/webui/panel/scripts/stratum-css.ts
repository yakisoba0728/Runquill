// Drops the rules of stratum.css that no part of the panel can match (design §6.8). Stratum ships one stylesheet for
// every component and landing block; the panel uses a third of them. A class is in use when it appears as a word in the
// panel's own source (src/, index.html, public/) or in a Stratum module the panel imports, following that module's own
// imports. Stratum builds a few classes from a prefix (`btn-${variant}`), so a prefix found that way keeps every class
// that starts with it. A selector is dropped only when one of its classes, outside :not()/:is()/:where()/:has(), is in
// no such place; a rule goes when all its selectors go. The result depends only on the sources, so builds stay
// byte-identical.
import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import postcss from "postcss";

const stratumImport = /import\s*(?:type\s*)?\{([^}]*)\}\s*from\s*["']@yakihyuk0728\/stratum-ui["']/g;
const relativeImport = /(?:import|export)\s*(?:[^"'`]*?from\s*)?["'](\.{1,2}\/[^"']+\.js)["']/g;

function files(dir: string, test: (path: string) => boolean): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    return statSync(path).isDirectory() ? files(path, test) : test(path) ? [path] : [];
  });
}

export interface Used {
  words: Set<string>;
  prefixes: Set<string>;
  /** The Stratum modules read, relative to its dist/. */
  modules: string[];
}

/** Every word (class names included) in the panel sources and the Stratum modules they import. */
export function usedWords(panelDir: string): Used {
  const stratumDir = join(panelDir, "node_modules/@yakihyuk0728/stratum-ui/dist");
  const sources = [
    ...files(join(panelDir, "src"), (path) => /\.(ts|tsx)$/.test(path) && !/\.test\.tsx?$/.test(path)),
    ...files(join(panelDir, "public"), (path) => path.endsWith(".js")),
    join(panelDir, "index.html"),
  ];
  // Which module exports each public name, from dist/index.js: import { A as x, B as y } from "./dir/File.js".
  const modules = new Map<string, string>();
  for (const match of readFileSync(join(stratumDir, "index.js"), "utf8").matchAll(/import\s*\{([^}]*)\}\s*from\s*"(\.\/[^"]+)"/g)) {
    for (const part of match[1].split(",")) modules.set(part.trim().split(/\s+as\s+/)[0], resolve(stratumDir, match[2]));
  }
  const pending: string[] = [];
  const text: string[] = [];
  for (const path of sources) {
    const source = readFileSync(path, "utf8");
    text.push(source);
    for (const match of source.matchAll(stratumImport)) {
      for (const part of match[1].split(",")) {
        const name = part.trim().replace(/^type\s+/, "").split(/\s+as\s+/)[0];
        const module = modules.get(name);
        if (module) pending.push(module);
      }
    }
  }
  const seen = new Set<string>();
  while (pending.length) {
    const path = pending.pop()!;
    if (seen.has(path)) continue;
    seen.add(path);
    const source = readFileSync(path, "utf8");
    text.push(source);
    for (const match of source.matchAll(relativeImport)) pending.push(resolve(dirname(path), match[1]));
  }
  const all = text.join("\n");
  const words = new Set(all.split(/[^\w:/.-]+/).flatMap((word) => [word, ...word.split(/[./]/)]).filter(Boolean));
  const prefixes = new Set([...all.matchAll(/([A-Za-z][\w-]*-)(?:\$\{|["'`]\s*\+)/g)].map((match) => match[1]));
  return { words, prefixes, modules: [...seen].map((path) => relative(stratumDir, path)).sort() };
}

const functional = /:(?:not|is|where|has)\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\)/g;
const unescape = (name: string) => name.replace(/\\(.)/g, "$1");

/** stratum.css without the rules nothing in the panel can match. */
export function purgeStratum(css: string, { words, prefixes }: Pick<Used, "words" | "prefixes">): string {
  const used = (name: string) => words.has(name) || [...prefixes].some((prefix) => name.startsWith(prefix));
  const keep = (selector: string) => [...selector.replace(functional, "").matchAll(/\.((?:\\.|[\w-])+)/g)].every((match) => used(unescape(match[1])));
  const root = postcss.parse(css);
  root.walkRules((rule) => {
    if (rule.parent?.type === "atrule" && /keyframes$/.test(rule.parent.name)) return;
    const selectors = rule.selectors.filter(keep);
    if (!selectors.length) rule.remove();
    else if (selectors.length !== rule.selectors.length) rule.selectors = selectors;
  });
  // Blocks left empty (@media, @layer, @supports, @container), innermost first.
  let removed = true;
  while (removed) {
    removed = false;
    root.walkAtRules((rule) => {
      if (rule.nodes && rule.nodes.length === 0) {
        rule.remove();
        removed = true;
      }
    });
  }
  return root.toString();
}
