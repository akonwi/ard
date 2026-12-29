// @ts-check
import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";
import ardGrammar from "./src/shiki/ard.mjs";

// https://astro.build/config
export default defineConfig({
  integrations: [
    starlight({
      title: "Ard Language",
      description:
        "A modern, statically-typed programming language designed for clarity, safety, and ease.",
      favicon: "/favicon.svg",
      logo: {
        src: "./src/assets/logo-bordered.png",
      },
      customCss: ["./src/styles/custom.css"],
      expressiveCode: {
        shiki: {
          langs: [ardGrammar],
        },
        customizeTheme: (theme) => {
          const isDark = theme.type === "dark";
          const palette = isDark
            ? {
                bg: "#181818",
                fg: "#E6E6E6",
                border: "#202127",
                comment: "#46474F",
                keyword: "#8B8B8B",
                punctuation: "#5C6974",
                string: "#C2C2C2",
                embedded: "#9592A4",
                constant: "#F9B98C",
                type: "#D8C6AA",
                namespace: "#E6E7A3",
                variable: "#E6E6E6",
              }
            : {
                bg: "#F5F1EB",
                fg: "#2B2A28",
                border: "#D7D0C7",
                comment: "#9B9389",
                keyword: "#7F786F",
                punctuation: "#938A80",
                string: "#5C5752",
                embedded: "#8A8398",
                constant: "#B97046",
                type: "#8D6F57",
                namespace: "#8D9146",
                variable: "#2B2A28",
              };

          theme.bg = palette.bg;
          theme.fg = palette.fg;
          theme.colors["editor.background"] = palette.bg;
          theme.colors["editor.foreground"] = palette.fg;
          theme.colors["panel.background"] = palette.bg;
          theme.colors["titleBar.activeBackground"] = palette.bg;
          theme.colors["tab.activeBackground"] = palette.bg;
          theme.colors["tab.inactiveBackground"] = palette.bg;
          theme.colors["titleBar.border"] = palette.border;
          theme.colors["editorGroupHeader.tabsBorder"] = palette.border;

          theme.settings.push(
            {
              name: "Ard comments",
              scope: ["comment", "comment.line.double-slash.ard"],
              settings: { foreground: palette.comment },
            },
            {
              name: "Ard keywords",
              scope: [
                "keyword",
                "keyword.control",
                "keyword.control.ard",
                "keyword.control.import.ard",
                "keyword.declaration.function.ard",
                "keyword.declaration.type.ard",
                "keyword.declaration.variable.ard",
                "keyword.declaration.implementation.ard",
                "storage.modifier.ard",
                "keyword.operator.logical.ard",
              ],
              settings: { foreground: palette.keyword },
            },
            {
              name: "Ard operators and punctuation",
              scope: [
                "keyword.operator",
                "keyword.operator.ard",
                "punctuation",
                "punctuation.separator.key-value.ard",
                "punctuation.separator.comma.ard",
                "punctuation.bracket",
                "punctuation.bracket.angle.ard",
                "punctuation.section.group.begin.ard",
                "punctuation.section.group.end.ard",
                "punctuation.definition.string.begin.ard",
                "punctuation.definition.string.end.ard",
                "punctuation.section.interpolation.begin.ard",
                "punctuation.section.interpolation.end.ard",
              ],
              settings: { foreground: palette.punctuation },
            },
            {
              name: "Ard strings",
              scope: [
                "string",
                "string.quoted.double.ard",
                "string.quoted.raw.ard",
              ],
              settings: { foreground: palette.string },
            },
            {
              name: "Ard escapes and embedded",
              scope: [
                "constant.character.escape",
                "constant.character.escape.ard",
                "meta.interpolation.ard",
                "variable.language.ard",
              ],
              settings: { foreground: palette.embedded },
            },
            {
              name: "Ard numbers booleans and constants",
              scope: [
                "constant",
                "constant.numeric",
                "constant.numeric.ard",
                "constant.language.boolean",
                "constant.language.boolean.ard",
                "constant.other.enum-value.ard",
                "variable.language.wildcard.ard",
              ],
              settings: { foreground: palette.constant },
            },
            {
              name: "Ard functions",
              scope: ["entity.name.function", "entity.name.function.ard"],
              settings: { foreground: palette.constant },
            },
            {
              name: "Ard types",
              scope: [
                "entity.name.type",
                "entity.name.type.ard",
                "entity.name.type.parameter.ard",
                "support.type.builtin.ard",
              ],
              settings: { foreground: palette.type },
            },
            {
              name: "Ard namespaces",
              scope: ["entity.name.namespace.ard"],
              settings: { foreground: palette.namespace },
            },
            {
              name: "Ard variables and properties",
              scope: [
                "variable",
                "variable.other.definition.ard",
                "variable.other.member.ard",
                "variable.parameter",
                "variable.parameter.ard",
                "variable.language",
              ],
              settings: { foreground: palette.variable },
            }
          );

          return theme;
        },
      },
      social: [
        {
          icon: "github",
          label: "GitHub",
          href: "https://github.com/akonwi/ard",
        },
      ],
      sidebar: [
        {
          label: "Getting Started",
          items: [
            { label: "Installation", slug: "getting-started/installation" },
            // { label: 'Your First Program', slug: 'getting-started/first-program' },
          ],
        },
        {
          label: "Language Guide",
          items: [
            { label: "Overview", slug: "guide/overview" },
            { label: "Types", slug: "guide/types" },
            { label: "Strings", slug: "guide/strings" },
            { label: "Variables", slug: "guide/variables" },
            { label: "Functions", slug: "guide/functions" },
            { label: "Control Flow", slug: "guide/control-flow" },
            { label: "Structs", slug: "guide/structs" },
            { label: "Enums", slug: "guide/enums" },
            { label: "Error Handling", slug: "guide/error-handling" },
            { label: "Pattern Matching", slug: "guide/pattern-matching" },
            { label: "Modules", slug: "guide/modules" },
            { label: "Dependencies", slug: "guide/dependencies" },
            { label: "Build values", slug: "guide/build-values" },
            { label: "Embedded files", slug: "guide/embedding" },
            { label: "Platform-specific code", slug: "guide/platforms" },
            { label: "Testing", slug: "guide/testing" },
            { label: "Formatting", slug: "guide/formatting" },
          ],
        },
        {
          label: "Advanced Topics",
          items: [
            { label: "Traits", slug: "advanced/traits" },
            { label: "Generics", slug: "advanced/generics" },
            { label: "Async Programming", slug: "advanced/async" },
            { label: "Go Interop", slug: "advanced/go-interop" },
            { label: "C Interop", slug: "advanced/c-interop" },
            { label: "Native target", slug: "advanced/native-target" },
            { label: "Memory without the collector", slug: "advanced/ownership" },
          ],
        },
        {
          label: "Standard Library",
          items: [
            {
              label: "Types",
              items: [
                { label: "Array", slug: "stdlib/fixed-array-type" },
                { label: "List", slug: "stdlib/list-type" },
                { label: "Slice", slug: "stdlib/slice-type" },
                { label: "Map", slug: "stdlib/map-type" },
                { label: "Maybe", slug: "stdlib/maybe" },
                { label: "Result", slug: "stdlib/result" },
              ],
            },
            {
              label: "Modules",
              items: [
                { label: "ard/async", slug: "stdlib/async" },
                { label: "ard/cli", slug: "stdlib/cli" },
                { label: "ard/decode", slug: "stdlib/decode" },
                { label: "ard/embed", slug: "stdlib/embed" },
                { label: "ard/json", slug: "stdlib/json" },
                { label: "ard/list", slug: "stdlib/list" },
                { label: "ard/map", slug: "stdlib/map" },
                { label: "ard/math", slug: "stdlib/math" },
                { label: "ard/regex", slug: "stdlib/regex" },
                { label: "ard/sync", slug: "stdlib/sync" },
                { label: "ard/testing", slug: "stdlib/testing" },
                { label: "ard/unsafe", slug: "stdlib/unsafe" },
              ],
            },
            {
              label: "Native modules",
              items: [
                { label: "ard/crypto", slug: "stdlib/crypto" },
                { label: "ard/encoding", slug: "stdlib/encoding" },
                { label: "ard/env", slug: "stdlib/env" },
                { label: "ard/fs", slug: "stdlib/fs" },
                { label: "ard/http", slug: "stdlib/http" },
                { label: "ard/io", slug: "stdlib/io" },
                { label: "ard/net", slug: "stdlib/net" },
                { label: "ard/process", slug: "stdlib/process" },
                { label: "ard/time", slug: "stdlib/time" },
                { label: "ard/tls", slug: "stdlib/tls" },
              ],
            },
          ],
        },
      ],
    }),
  ],
});
