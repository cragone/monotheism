// Run: node --test scripts/vector.test.mjs   (checks TS signing == Go signing)
import test from "node:test";
import assert from "node:assert/strict";
import { ed25519 } from "@noble/curves/ed25519";
import { bytesToHex } from "@noble/hashes/utils";
import { signEnvelope } from "../src/envelope.ts";

test("matches the Go vector", () => {
  const seed = Uint8Array.from({ length: 32 }, (_, i) => i + 1);
  const pub = bytesToHex(ed25519.getPublicKey(seed));
  assert.equal(pub, "79b5562e8fe654f94078b112e8a98ba7901f853ae695bed7e0e3910bad049664");
  const e = signEnvelope(seed, pub, { type: "post", body: "hello <spam>   é世" }, 1700000000);
  assert.equal(e.uid, "c0f6d3868bd13a482f3c2e90a9789ee6d2b9741303a794e3ef3fdb7eb8521f03");
  assert.equal(e.sig, "6cb558c08bf59c2fdeb1f31456a51262140a48e53cf65b5caf371a6911067e733100e757fce80fd96044b3ac3524be4e53673466ba0de134fcb46a53636b2001");
});
