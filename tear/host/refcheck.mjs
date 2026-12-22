// refcheck.mjs — runs the installed @anomaly/tear request decoder over the
// request frames on stdin and prints one verdict per frame: "accept" or
// "reject". TestReferenceDecoderFieldSweep (protocol_test.go) feeds it the
// sweep's frames and compares the Go host's parseRequest verdict against the
// reference's for the same frame. Frames are single-line JSON; blank lines
// are skipped without a verdict, the way serveSystemOn skips them.
//
// Usage: node refcheck.mjs <path-to-dist/host/system/protocol.js>
import { pathToFileURL } from "node:url";
import { createInterface } from "node:readline";

const [pkgPath] = process.argv.slice(2);
if (!pkgPath) {
	console.error("usage: node refcheck.mjs <path-to-protocol.js>");
	process.exit(2);
}
const { decodeSystemRequest } = await import(pathToFileURL(pkgPath).href);
const rl = createInterface({ input: process.stdin, terminal: false });
rl.on("line", (line) => {
	if (line.trim() === "") return;
	try {
		decodeSystemRequest(line);
		console.log("accept");
	} catch {
		console.log("reject");
	}
});