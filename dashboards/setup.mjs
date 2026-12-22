// Creates or updates the Guelta dashboards in Metabase. Run it again after changing a
// query: cards and dashboards are matched by name inside the "Guelta" collection and
// overwritten, so make your own variants under other names. See docs/dashboards.md.
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const COLLECTION = "Guelta";
const DATABASE = "Guelta";
const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

const FILTERS = [
  { name: "app", label: "App", tag: "text", type: "string/=" },
  { name: "days", label: "Days", tag: "number", type: "number/=" },
  { name: "country", label: "Country", tag: "text", type: "string/=" },
  { name: "version", label: "App version", tag: "text", type: "string/=" },
];

/** Resolves path below base, which may itself have a path such as /metabase. */
export const under = (base, path) => new URL(path, base.replace(/\/*$/, "/"));

export async function setup({ url, apiKey, user, password, clickhouse, app }) {
  const headers = { "Content-Type": "application/json" };
  const call = async (method, path, body) => {
    const r = await fetch(under(url, `api/${path}`), { method, headers, body: body && JSON.stringify(body) });
    const text = await r.text();
    if (!r.ok) throw new Error(`${method} ${path}: HTTP ${r.status} ${text.slice(0, 500)}`);
    return text && JSON.parse(text);
  };
  if (apiKey) headers["X-API-Key"] = apiKey;
  else headers["X-Metabase-Session"] = (await call("POST", "session", { username: user, password })).id;

  const list = async (path) => {
    const r = await call("GET", path);
    return r.data ?? r;
  };
  /** Updates the item of that name, or creates it. */
  const upsert = async (existing, kind, body) => {
    const found = existing.find((e) => e.name == body.name);
    return found ? call("PUT", `${kind}/${found.id}`, body) : call("POST", kind, body);
  };

  const database = await upsert(await list("database"), "database", {
    name: DATABASE,
    engine: "clickhouse",
    details: {
      host: clickhouse.host, port: clickhouse.port, ssl: clickhouse.ssl,
      user: clickhouse.user, password: clickhouse.password,
      dbname: "guelta", "enable-multiple-db": false,
    },
  });
  const collections = await list("collection");
  const collection = collections.find((c) => c.name == COLLECTION && !c.archived) ?? (await call("POST", "collection", { name: COLLECTION }));
  const items = await list(`collection/${collection.id}/items?models=card&models=dashboard&limit=1000`);
  const cards = items.filter((i) => i.model == "card");
  const boards = items.filter((i) => i.model == "dashboard");

  const result = {};
  for (const [name, spec] of Object.entries(JSON.parse(read("dashboards.json")))) {
    const defaults = { app, days: spec.days ?? 14 };
    const dashcards = [];
    for (const c of spec.cards) {
      const query = read(`queries/${c.query}.sql`);
      const used = FILTERS.filter((f) => query.includes(`{{${f.name}}}`));
      const card = await upsert(cards, "card", {
        name: c.title,
        description: query.match(/^(-- .*\n)+/)[0].replace(/^-- /gm, "").replaceAll("\n", " ").trim(),
        collection_id: collection.id,
        display: c.display,
        dataset_query: {
          type: "native",
          database: database.id,
          native: {
            query,
            "template-tags": Object.fromEntries(used.map((f) => [f.name, {
              id: `guelta-${f.name}`, name: f.name, "display-name": f.label, type: f.tag,
              ...(f.name in defaults && { required: true, default: defaults[f.name] }),
            }])),
          },
        },
        visualization_settings: {
          ...(c.display == "funnel"
            ? { "funnel.dimension": c.x, "funnel.metric": c.y[0] }
            : c.x && { "graph.dimensions": [c.x], "graph.metrics": c.y }),
          // How to draw days without data; the default line would hide an outage.
          ...(c.missing && { series_settings: Object.fromEntries(c.y.map((y) => [y, { "line.missing": c.missing }])) }),
          column_settings: Object.fromEntries((c.percent ?? []).map((p) => [JSON.stringify(["name", p]), { number_style: "percent", decimals: 1 }])),
        },
      });
      const [row, col, size_x, size_y] = c.at;
      dashcards.push({
        id: -1 - dashcards.length, card_id: card.id, row, col, size_x, size_y,
        parameter_mappings: used.map((f) => ({
          parameter_id: `guelta-${f.name}`, card_id: card.id, target: ["variable", ["template-tag", f.name]],
        })),
      });
    }
    const board = await upsert(boards, "dashboard", { name, description: spec.description, collection_id: collection.id });
    result[name] = await call("PUT", `dashboard/${board.id}`, {
      dashcards,
      parameters: FILTERS.map((f) => ({
        id: `guelta-${f.name}`, name: f.label, slug: f.name, type: f.type, sectionId: f.tag == "number" ? "number" : "string",
        ...(f.name in defaults && { default: [defaults[f.name]], required: true }),
      })),
    });
  }
  return { call, dashboards: result };
}

if (import.meta.url == pathToFileURL(process.argv[1]).href) {
  const env = (name, fallback) => {
    const v = process.env[name] ?? fallback;
    if (v === undefined) {
      console.error(`${name} is not set; see docs/dashboards.md`);
      process.exit(1);
    }
    return v;
  };
  const apiKey = process.env.METABASE_API_KEY;
  const { dashboards } = await setup({
    url: env("METABASE_URL"),
    apiKey,
    user: apiKey ? "" : env("METABASE_USER"),
    password: apiKey ? "" : env("METABASE_PASSWORD"),
    app: env("GUELTA_APP"),
    clickhouse: {
      host: env("CLICKHOUSE_HOST", "localhost"),
      port: +env("CLICKHOUSE_PORT", "8123"),
      ssl: env("CLICKHOUSE_SSL", "false") == "true",
      user: env("CLICKHOUSE_USER"),
      password: env("CLICKHOUSE_PASSWORD"),
    },
  });
  for (const [name, d] of Object.entries(dashboards)) console.log(`${name}: ${under(process.env.METABASE_URL, `dashboard/${d.id}`)}`);
}
