const assert = require('node:assert/strict');
const fs = require('node:fs');

const binary = new WebAssembly.Module(fs.readFileSync(process.argv[2]));
const {
  sum_until, guarded_division, choose, exact_integer, exact_float, char_order, static_text, memory,
} = new WebAssembly.Instance(binary).exports;

assert.equal(sum_until(8n), 16n);
assert.equal(guarded_division(0n), 1);
assert.equal(guarded_division(6n), 0);
assert.equal(choose(1), 1n);
assert.equal(choose(0), 2n);
assert.equal(exact_integer(), 9223372036854775807n);
assert.equal(exact_float(), -1.2345678901234567);
assert.equal(char_order(), 1);

const expected = Buffer.from('Aé你好🌍');
const text = Buffer.from(memory.buffer, static_text(), expected.length);
assert.deepEqual(text, expected);
