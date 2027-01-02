import { fileURLToPath } from "node:url"

/** @type {import('@hey-api/openapi-ts').UserConfig} */
const config = {
  input: fileURLToPath(new URL("../../openapi/base.yaml", import.meta.url)),
  parser: {
    filters: {
      operations: {
        include: [
          "DELETE /api/agent/{agentName}/dashboard/{dashboardName}",
          "DELETE /api/workflow/{agentName}",
          "DELETE /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}",
          "GET /api/agent/{agentName}/dashboard",
          "GET /api/agent/{agentName}/dashboard/{dashboardName}",
          "GET /api/workflow/{agentName}",
          "GET /api/workflow/{agentName}/schedule",
          "GET /api/workflow/{agentName}/{workflowName}",
          "GET /api/workflow/{agentName}/{workflowName}/run",
          "GET /api/workflow/{agentName}/{workflowName}/run/{runName}",
          "GET /api/agent/{agentName}/steps/{scope}/{scopeId}",
          "PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/nodes/{nodeName}/status",
          "PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/status",
          "GET /api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/rows",
          "POST /api/agent/{agentName}/dashboard",
          "POST /api/agent/{agentName}/dashboard/{dashboardName}/query",
          "PUT /api/agent/{agentName}/dashboard/{dashboardName}",
          "POST /api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/data",
          "POST /api/workflow/{agentName}",
          "POST /api/workflow/{agentName}/{workflowName}/run",
          "POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/download",
          "POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/upload",
          "POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches",
          "POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches/{batchId}/cancel",
          "POST /api/workflow/{agentName}/{workflowName}/run/{runName}/cancel",
          "POST /api/agent/{agentName}/steps/{scope}/{scopeId}/receive",
          "POST /api/workflow/{agentName}/{workflowName}/schedule",
          "POST /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}/run",
          "PUT /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}",
        ],
      },
      // Path-level parameters survive pruning even when every operation of the path is dropped.
      parameters: { include: ["/.*/"] },
      // Tool and browser worker contracts validated outside any gateway call.
      schemas: {
        include: [
          "AgentTool",
          "BrowserCursorHint",
          "BrowserDevTarget",
          "BrowserInput",
          "BrowserRequest",
          "BrowserResult",
          "MessageActor",
        ],
      },
    },
  },
  output: {
    path: fileURLToPath(new URL("./lib/gateway/client", import.meta.url)),
    postProcess: ["prettier"],
    tsConfigPath: "tsconfig.json",
  },
  plugins: [
    {
      name: "@hey-api/sdk",
      operations: {
        strategy: "flat",
      },
      validator: {
        request: false,
      },
    },
    {
      name: "zod",
      dates: {
        offset: true,
      },
      "~resolvers": {
        string(ctx) {
          if (ctx.schema.format !== "markdown" || ctx.schema.maxLength === undefined) return
          const { $, schema } = ctx
          // OpenAPI lengths count Unicode code points, but Zod's .max counts UTF-16 units.
          return ctx.nodes
            .base(ctx)
            .attr("refine")
            .call(
              $.func()
                .param("value")
                .do(
                  $.binary(
                    $("Array").attr("from").call($("value")).attr("length"),
                    "<=",
                    $.literal(schema.maxLength)
                  ).return()
                ),
              $.object().prop(
                "error",
                $.literal(`Custom instructions must be at most ${schema.maxLength} characters`)
              )
            )
        },
      },
    },
    {
      name: "@hey-api/client-fetch",
      baseUrl: "http://localhost",
    },
  ],
}

export default config
