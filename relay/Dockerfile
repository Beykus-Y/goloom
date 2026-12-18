# syntax=docker/dockerfile:1.6
FROM node:24-slim
WORKDIR /app
COPY --from=pulse_upstream package.json package-lock.json ./
RUN npm ci --omit=dev
COPY --from=pulse_upstream src ./src
COPY --from=pulse_upstream LICENSE ./LICENSE
COPY apply-sync.mjs /tmp/apply-sync.mjs
RUN node /tmp/apply-sync.mjs /app && mkdir -p /app/data && chown -R node:node /app
USER node
ENV NODE_ENV=production HOST=0.0.0.0 PORT=8787
EXPOSE 8787
CMD ["node", "src/index.js"]
