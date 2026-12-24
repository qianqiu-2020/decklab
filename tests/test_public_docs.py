"""Documentation coverage must detect new interfaces without importing collectors."""
from pathlib import Path
import tempfile
import unittest

from tools.check_public_docs import GUIDES, check


class PublicDocumentationTests(unittest.TestCase):
    def fixture(self, directory):
        root = Path(directory)
        (root / 'native/mcp-gateway/internal/stationcore').mkdir(parents=True)
        (root / 'docs/reference').mkdir(parents=True)
        for guide in GUIDES:
            path = root / ('docs/' + guide + '.md')
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('')
        (root / 'docs/reference/http-api.md').write_text('/healthz')
        return root

    def test_withdrawal_and_registration_clients_keep_their_center_routes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = self.fixture(directory)
            station = root / 'native/mcp-gateway/internal/stationfleet'
            station.mkdir()
            (station / 'node.go').write_text(
                'n.center(ctx, c.Center, "sync", c.Token, m)\n'
                'n.releaseRequest(ctx, c, "self-rename", m)\n'
                'n.releaseRequest(ctx, c, "unenroll", m)\n'
                'n.centerRequest(ctx, c.Center, route, c.Token, m, true)\n')
            _, routes, _ = check(root)
            self.assertEqual(routes, {'/healthz', '/api/fleet/sync', '/api/fleet/self-rename', '/api/fleet/unenroll'})

    def test_missing_new_route_and_environment_are_reported_without_import(self):
        with tempfile.TemporaryDirectory() as directory:
            root = self.fixture(directory)
            (root / 'native/mcp-gateway/web.go').write_text(
                'panic("must not execute")\n'
                'port := os.Getenv("DECKLAB_FUTURE_OPTION")\n'
                'if route == "/api/future" { return }\n')
            environment, routes, missing = check(root)
            self.assertIn('DECKLAB_FUTURE_OPTION', environment)
            self.assertIn('/api/future', routes)
            self.assertEqual(len(missing), 2)
            (root / 'docs/reference/http-api.md').write_text('/healthz and `/api/future`')
            (root / 'docs/reference/environment.md').write_text('`DECKLAB_FUTURE_OPTION`')
            self.assertEqual(check(root)[2], [])

    def test_prefixed_actions_are_not_confused_with_top_level_routes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = self.fixture(directory)
            (root / 'native/mcp-gateway/internal/stationcore/http.go').write_text(
                'switch r.path {\n'
                'case "send":\n'
                'case "file-transfer/start", "file-transfer/chunk":\n'
                '}\n')
            (root / 'native/mcp-gateway/web.go').write_text('prefix = "/api/artifact-"\n')
            routes = check(root)[1]
            self.assertEqual(routes, {'/healthz', '/api/send',
                                     '/api/file-transfer/start', '/api/file-transfer/chunk'})

    def test_near_match_does_not_document_a_different_route(self):
        with tempfile.TemporaryDirectory() as directory:
            root = self.fixture(directory)
            (root / 'native/mcp-gateway/web.go').write_text('route = "/api/task"\n')
            (root / 'docs/reference/http-api.md').write_text('/healthz `/api/tasks`')
            self.assertEqual(check(root)[2], ['Undocumented API route: /api/task'])


if __name__ == '__main__':
    unittest.main()
