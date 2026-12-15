import { defineConfig, globalIgnores } from "eslint/config"
import nextVitals from "eslint-config-next/core-web-vitals"
import prettier from "eslint-config-prettier/flat"
import pluginQuery from "@tanstack/eslint-plugin-query"

const restrictedPaths = [
  {
    name: "@tanstack/react-table",
    importNames: ["createFilteredRowModel", "createPaginatedRowModel", "createSortedRowModel"],
    message: "Table filtering, pagination, and sorting must run at the data source.",
  },
]

const eslintConfig = defineConfig([
  ...nextVitals,
  prettier,
  ...pluginQuery.configs["flat/recommended-strict"],
  {
    rules: {
      "no-restricted-imports": ["error", { paths: restrictedPaths }],
    },
  },
  {
    files: ["{app,components,data,features,hooks}/**"],
    rules: {
      "no-restricted-imports": [
        "error",
        {
          paths: restrictedPaths,
          patterns: [
            {
              regex: "(^|/)lib/gateway/client/(client|core)([./]|$)",
              allowTypeImports: true,
              message: "Import the configured gateway SDK from @/lib/gateway/client.",
            },
          ],
        },
      ],
    },
  },
  // Override default ignores of eslint-config-next.
  globalIgnores([
    // Default ignores of eslint-config-next:
    ".next/**",
    "out/**",
    "build/**",
    "next-env.d.ts",
    ".ref/**",
  ]),
])

export default eslintConfig
