// The sample panel's answers must have the server's shapes, or a screen that works in the demo breaks on a live panel
// (and the other way round). Checks every fixture against api/openapi.yaml: required fields present, no null where
// the server omits the field, integers where the server sends integers.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { answer, sample, scenarios } from ".";

interface Property { types: string[]; ref?: string; items?: Property }
interface Schema { required: string[]; properties: Record<string, Property>; type?: string }

/**
 * Reads components.schemas line by line: the file is the repository's contract and is written in one regular layout
 * (four spaces a schema, eight a property). Enough for required, type, $ref, oneOf with null, and array items.
 */
function readSchemas(text: string) {
  const schemas: Record<string, Schema> = {};
  let schema: Schema | undefined;
  let property: Property | undefined;
  let inItems = false;
  let inSchemas = false;
  const types = (value: string) => value.replace(/[[\]']/g, "").split(",").map((type) => type.trim()).filter(Boolean);
  for (const line of text.split("\n")) {
    if (/^ {2}schemas:$/.test(line)) inSchemas = true;
    else if (/^ {0,2}\S/.test(line)) inSchemas = false;
    if (!inSchemas) continue;
    let match: RegExpExecArray | null;
    if ((match = /^ {4}(\w+):$/.exec(line))) {
      schemas[match[1]] = schema = { required: [], properties: {} };
      property = undefined;
    } else if (schema && !property && (match = /^ {6}type: (\w+)$/.exec(line))) {
      schema.type = match[1];
    } else if (schema && (match = /^ {6}required: \[(.*)\]$/.exec(line))) {
      schema.required = types(match[1]);
    } else if (schema && (match = /^ {8}(\w+):$/.exec(line))) {
      schema.properties[match[1]] = property = { types: [] };
      inItems = false;
    } else if (property && /^ {10}items:$/.test(line)) {
      inItems = true;
      property.items = { types: [] };
    } else if (property && (match = /^ {10}(?:- )?(?:type: (.+)|\$ref: '#\/components\/schemas\/(\w+)')$/.exec(line))) {
      inItems = false;
      if (match[1]) property.types.push(...types(match[1]));
      else property.ref = match[2];
    } else if (property && (match = /^ {12}- (?:type: (.+)|\$ref: '#\/components\/schemas\/(\w+)')$/.exec(line))) {
      if (match[1]) property.types.push(...types(match[1]));
      else property.ref = match[2];
    } else if (property?.items && inItems && (match = /^ {12}(?:type: (.+)|\$ref: '#\/components\/schemas\/(\w+)')$/.exec(line))) {
      if (match[1]) property.items.types.push(...types(match[1]));
      else property.items.ref = match[2];
    }
  }
  return schemas;
}

const schemas = readSchemas(readFileSync(join(__dirname, "../../../../../api/openapi.yaml"), "utf8"));

function check(value: unknown, name: string, path: string, problems: string[]) {
  const schema = schemas[name];
  if (!schema) throw new Error("no schema " + name);
  if (schema.type && schema.type !== "object") {
    if (typeof value !== schema.type) problems.push(path + ": " + JSON.stringify(value) + " is not " + schema.type);
    return;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    problems.push(path + ": not an object");
    return;
  }
  const record = value as Record<string, unknown>;
  for (const key of schema.required) if (record[key] === undefined) problems.push(path + "." + key + ": required");
  for (const [key, field] of Object.entries(record)) {
    const property = schema.properties[key];
    if (property && field !== undefined) checkValue(field, property, path + "." + key, problems);
  }
}

function checkValue(value: unknown, property: Property, path: string, problems: string[]) {
  if (value === null) {
    if (!property.types.includes("null")) problems.push(path + ": null, but the server omits it or sends a value");
    return;
  }
  if (property.ref) return check(value, property.ref, path, problems);
  const kind = Array.isArray(value) ? "array" : typeof value;
  const allowed = property.types.filter((type) => type !== "null");
  if (!allowed.length) return;
  const fits = allowed.some((type) => type === kind || (type === "integer" && Number.isInteger(value)) || (type === "number" && kind === "number"));
  if (!fits) problems.push(path + ": " + JSON.stringify(value) + " is not " + allowed.join(" or "));
  if (Array.isArray(value) && property.items) value.forEach((item, index) => checkValue(item, property.items!, path + "[" + index + "]", problems));
}

const problems = (value: unknown, name: string) => {
  const found: string[] = [];
  check(JSON.parse(JSON.stringify(value)), name, name, found);
  return found;
};

const get = (path: string) => {
  const url = new URL(path, "http://panel/");
  return answer(url.pathname, url.searchParams);
};

describe("sample answers", () => {
  it("reads the schemas it checks against", () => {
    expect(schemas.Snapshot.required).toContain("poll_failed");
    expect(schemas.HostUsage.properties.memory_bytes.types).toEqual(["integer"]);
    expect(schemas.Snapshot.properties.recent.items?.ref).toBe("CompletedJob");
  });

  it.each(scenarios)("sends a %s snapshot the server could send", (scenario) => {
    expect(problems(sample(scenario).snapshot, "Snapshot")).toEqual([]);
  });

  it.each([
    ["/api/jobs", "JobHistoryPage"],
    ["/api/jobs/4823", "HistoryJob"],
    ["/api/jobs/4825", "HistoryJob"],
    ["/api/jobs/4836", "HistoryJob"],
    ["/api/usage/rightsizing", "RightsizingReport"],
    ["/api/usage/rightsizing?group=job", "RightsizingReport"],
    ["/api/usage?group=repository", "UsageReport"],
    ["/api/elastic", "ElasticReport"],
    ["/api/hosts/resources", "HostResourcesReport"],
    ["/api/hosts/resources?disk=1", "HostResourcesReport"],
    ["/api/backups/status", "BackupStatus"],
    ["/api/migrate/status", "MigrationStatus"],
    ["/api/migrate/preview", "MigrationPreview"],
    ["/api/metrics/catalog", "MetricsCatalog"],
    ["/api/metrics/query?series=queue.ready&series=jobs.finished.success", "MetricsQueryResult"],
    ["/api/metrics/query?series=slots.used&scope=host:*&agg=max", "MetricsQueryResult"],
    ["/api/incidents", "IncidentPage"],
    ["/api/incidents?status=resolved&limit=1", "IncidentPage"],
    ["/api/incidents/31", "Incident"],
  ])("answers GET %s as a %s", (path, name) => {
    expect(problems(get(path), name)).toEqual([]);
  });
});
