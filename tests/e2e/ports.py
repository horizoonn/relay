from contextlib import ExitStack
import os
import socket


def loopback_ports(count, *, offset=0):
    if count < 1:
        raise ValueError("count must be >= 1")
    if offset < 0:
        raise ValueError("offset must be >= 0")
    configured_base = os.environ.get("RELAY_TEST_PORT_BASE")
    base = int(configured_base) if configured_base else None
    if base is not None and not 1 <= base <= 65536 - offset - count:
        raise ValueError(f"RELAY_TEST_PORT_BASE must leave room for {offset + count} TCP ports")

    ports = []
    with ExitStack() as listeners:
        for index in range(count):
            listener = listeners.enter_context(socket.socket())
            listener.bind(("127.0.0.1", base + offset + index if base is not None else 0))
            ports.append(listener.getsockname()[1])
    return ports


if __name__ == "__main__":
    import sys

    count = int(sys.argv[1]) if len(sys.argv) > 1 else 1
    print(" ".join(str(port) for port in loopback_ports(count)))
