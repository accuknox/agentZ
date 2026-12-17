FROM oven/bun:1.4.5 AS deps

WORKDIR /app

COPY package.json bun.lock ./
COPY patches ./patches
RUN --mount=type=cache,target=/root/.bun/install/cache \
    bun install --frozen-lockfile --ignore-scripts

FROM deps AS migration-deps

# Pack the CLI's installed dependency tree without resolving new versions.
RUN --network=none bun pm pkg set --json 'files=["package.json"]' \
    'bundledDependencies=["drizzle-kit","drizzle-orm","pg","dotenv"]' && \
    bun pm pack --ignore-scripts --filename /migrations.tgz && \
    mkdir /migrations && tar -xzf /migrations.tgz -C /migrations --strip-components=1

FROM oven/bun:1.4.5 AS builder

WORKDIR /app

COPY --from=deps /app/node_modules ./node_modules
COPY . .

ENV NEXT_TELEMETRY_DISABLED=1
ENV NODE_ENV=production
RUN bun run build

FROM oven/bun:1.4.5-slim AS runner

RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates && rm -rf /var/lib/apt/lists/*

WORKDIR /app

ENV NEXT_TELEMETRY_DISABLED=1
ENV NODE_ENV=production
ENV HOSTNAME=0.0.0.0
ENV PORT=3000

COPY --from=builder --chown=bun:bun /app/public ./public
RUN mkdir .next && chown bun:bun .next
COPY --from=builder --chown=bun:bun /app/.next/standalone ./
COPY --from=builder --chown=bun:bun /app/.next/static ./.next/static
COPY --from=builder --chown=bun:bun /app/bootstrap.cjs ./bootstrap.cjs
COPY --from=migration-deps --chown=bun:bun /migrations/node_modules ./node_modules
COPY --from=builder --chown=bun:bun /app/drizzle.config.ts ./drizzle.config.ts
COPY --from=builder --chown=bun:bun /app/db/migrations ./db/migrations

EXPOSE 3000

USER bun

CMD ["bun", "bootstrap.cjs"]
