import assert from "node:assert/strict";
import { test } from "vitest";
import { Kind, PrimitiveKind } from "../src/vm/contract.generated";
import { TypeRegistry, detachTypeClosure, primitive } from "../src/vm/value";

test("a registry shares primitive types with the same identity", () => {
  const registry = new TypeRegistry("registry-test", undefined);
  const first = primitive(registry, PrimitiveKind.PrimitiveInt);
  const second = primitive(registry, PrimitiveKind.PrimitiveInt);
  assert.equal(first, second);
  assert.notEqual(first, primitive(registry, PrimitiveKind.PrimitiveString));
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
