"""Frozen Linux desktop worker. The installed launcher retains its original path."""
import sys


def main(argv):
    if argv != ['--desktop-worker']:
        print('Usage: decklab-mcp-worker --desktop-worker', file=sys.stderr)
        return 2
    from decklab_core.desktop_providers import worker_main
    return worker_main()


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
