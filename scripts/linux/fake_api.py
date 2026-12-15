#!/usr/bin/env python3
"""A local stand-in for the Lens Proof Sign API. It only answers GET /v1/usage."""
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/v1/usage":
            body = json.dumps({"status": "trial", "starterRemaining": 7}).encode()
            self.send_response(200)
        else:
            body = b'{"error":{"code":"not_found"}}'
            self.send_response(404)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
