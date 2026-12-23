import os
import sys


def ping(host):
    """Pings the host the user typed."""
    return os.system("ping -c 1 " + host)


if __name__ == "__main__":
    sys.exit(ping(sys.argv[1]))
