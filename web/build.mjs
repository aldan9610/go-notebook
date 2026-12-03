// Builds the embedded front-end assets of go-notebook without any
// network access: Tailwind + DaisyUI are compiled from the dependencies
// committed in web/node_modules and the third-party scripts are copied
// into internal/web/static/vendor.
//
//   node web/build.mjs        (or: task build-web)
import { execFileSync } from 'node:child_process';
import { copyFileSync, mkdirSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const out = join(here, '..', 'internal', 'web', 'static');
const vendor = join(out, 'vendor');
mkdirSync(join(vendor), { recursive: true });
mkdirSync(join(out, 'css'), { recursive: true });

const files = {
  'htmx.org/dist/htmx.min.js': 'htmx.min.js',
  'alpinejs/dist/cdn.min.js': 'alpine.min.js',
  'marked/marked.min.js': 'marked.min.js',
  'dompurify/dist/purify.min.js': 'purify.min.js',
  'codemirror/lib/codemirror.js': 'codemirror.min.js',
  'codemirror/lib/codemirror.css': 'codemirror.min.css',
  'codemirror/mode/shell/shell.js': 'codemirror-shell.min.js',
  'codemirror/mode/python/python.js': 'codemirror-python.min.js',
  'codemirror/mode/javascript/javascript.js': 'codemirror-javascript.min.js',
  'codemirror/mode/markdown/markdown.js': 'codemirror-markdown.min.js',
  '@xterm/xterm/lib/xterm.js': 'xterm.min.js',
  '@xterm/xterm/css/xterm.css': 'xterm.min.css',
  '@xterm/addon-fit/lib/addon-fit.js': 'xterm-addon-fit.min.js',
};

for (const [src, dest] of Object.entries(files)) {
  copyFileSync(join(here, 'node_modules', src), join(vendor, dest));
}
console.log(`copied ${Object.keys(files).length} vendor files`);

execFileSync(
  process.execPath,
  [
    join(here, 'node_modules', 'tailwindcss', 'lib', 'cli.js'),
    '-c', join(here, 'tailwind.config.mjs'),
    '-i', join(here, 'src', 'app.css'),
    '-o', join(out, 'css', 'app.css'),
    '--minify',
  ],
  { cwd: here, stdio: 'inherit' },
);
console.log('built internal/web/static/css/app.css');
