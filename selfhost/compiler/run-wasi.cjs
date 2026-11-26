// Run a trusted WASI preview 1 command for the bootstrap gates.
const fs = require('node:fs');
const path = require('node:path');
const { WASI } = require('node:wasi');

const [modulePath, ...args] = process.argv.slice(2);
const preopens = { '.': process.cwd() };
for (const argument of args) {
  if (path.isAbsolute(argument)) {
    const directory = path.dirname(argument);
    preopens[directory] = directory;
  }
}

const wasi = new WASI({
  version: 'preview1',
  args: [modulePath, ...args],
  preopens,
  returnOnExit: true,
});
const moduleBytes = fs.readFileSync(modulePath);
const binary = new WebAssembly.Module(moduleBytes);
const instance = new WebAssembly.Instance(binary, wasi.getImportObject());
process.exitCode = wasi.start(instance);
