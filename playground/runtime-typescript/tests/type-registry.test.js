import assert from "node:assert/strict";
import { test } from "vitest";
import { Kind, PrimitiveKind } from "../src/vm/contract.generated";
import { decodeJson } from "../src/vm/json";
import { TypeRegistry, detachTypeClosure, primitive } from "../src/vm/value";

test("a registry shares primitive types with the same identity", () => {
  const registry = new TypeRegistry("registry-test", undefined);
  const first = primitive(registry, PrimitiveKind.PrimitiveInt);
  const second = primitive(registry, PrimitiveKind.PrimitiveInt);
  assert.equal(first, second);
  assert.notEqual(first, primitive(registry, PrimitiveKind.PrimitiveString));
});

test("composite identity resolves aliases and preserves defined element types", async () => {
  const named = (id) => ({
    kind: Kind.Named,
    named: { module_path: "example", decl_id: id },
    node: id,
    primitive: 0,
  });
  const underlying = { kind: Kind.Primitive, primitive: PrimitiveKind.PrimitiveInt };
  const nodes = ["A", "B", "Alias"].flatMap((id) => [
    {
      id,
      kind: Kind.Named,
      identity: named(id).named,
      ...(id === "Alias" ? { alias: true, alias_target: named("A") } : { underlying }),
    },
    { id: "[]" + id, kind: Kind.Slice, elem: named(id) },
  ]);
  const data = new TextEncoder().encode(JSON.stringify({ nodes }));
  const registry = new TypeRegistry("example", await decodeJson(data, data.length));
  const slice = (id) =>
    registry.runtime({
      kind: Kind.Slice,
      primitive: 0,
      named: { module_path: "", decl_id: "" },
      node: "[]" + id,
    });
  assert.ok(registry.identical(slice("Alias"), slice("A")));
  assert.ok(!registry.identical(slice("Alias"), slice("B")));
  assert.deepEqual(registry.identity(slice("Alias")), registry.identity(slice("A")));
});

test("detached storage type closure does not retain its source registry", () => {
  const registry = new TypeRegistry("registry-test", undefined);
  const int = primitive(registry, PrimitiveKind.PrimitiveInt);
  const aggregate = registry.runtime({
    kind: Kind.Struct,
    primitive: 0,
    named: { module_path: "", decl_id: "" },
    node: "aggregate",
  });
  aggregate.dynamic = {
    kind: Kind.Struct,
    fields: [{ name: "value", type: int, tag: new Uint8Array(), embedded: false }],
  };
  const closure = detachTypeClosure(aggregate);
  assert.notEqual(closure.root.registry, registry);
  assert.equal(closure.root.registry.key(closure.root), registry.key(aggregate));
  assert.equal(closure.root.registry.node(closure.root), undefined);
  assert.ok(closure.entries.length > 0);
});
