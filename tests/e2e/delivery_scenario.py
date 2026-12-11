"""Delivery acceptance scenario for the shared Identity HTTPS fixture."""
import http.cookiejar
import json
import secrets
import ssl
import time
import urllib.request


def read_frame(response):
    lines = []
    while line := response.readline():
        if line == b"\n":
            return lines
        lines.append(line.decode().rstrip("\n"))
    return lines


def check_delivery(request, compose, work, wait_ready, origin):
    root = "/api/v1/delivery"
    marker = "delivery-runtime-" + secrets.token_hex(8)
    credentials = {"email": f"{marker}@example.com", "password": "correct password with sufficient length"}
    foreign = {"email": f"other-{marker}@example.com", "password": credentials["password"]}
    for account in (credentials, foreign):
        request("register Delivery account", "POST", "/api/v1/auth/register", 201, account)

    def login(name, account):
        jar = work / (name + ".cookies")
        request("login " + name, "POST", "/api/v1/auth/login", 200, account, jar)
        jar.write_bytes((work / "next.cookies").read_bytes())
        return jar

    phone = login("phone", credentials)
    laptop = login("laptop", credentials)
    stranger = login("stranger", foreign)
    request("no session", "GET", root + "/clients", 401)
    oversized = request("Delivery gateway body limit", "POST", root + "/clients", 413, {"name": "x" * 4096}, jar=phone)
    assert oversized["code"] == "PAYLOAD_TOO_LARGE"
    no_csrf = work / "no-csrf.cookies"
    no_csrf.write_text("\n".join(line for line in phone.read_text().splitlines()
                                if "\t__Host-relay_csrf\t" not in line) + "\n")
    request("CSRF required", "POST", root + "/clients", 403, {"name": "Rejected"}, no_csrf)

    def register(name, jar):
        return request("register client " + name, "POST", root + "/clients", 201, {"name": name}, jar)["client_id"]

    phone_id = register("Phone", phone)
    laptop_id = register("Laptop", laptop)
    stranger_id = register("Other account", stranger)
    own = request("list registered clients", "GET", root + "/clients", 200, jar=phone)
    assert {entry["client_id"] for entry in own["clients"]} == {phone_id, laptop_id}

    def capture(key, payload):
        return request("capture", "POST", "/api/v1/items", 201, payload, phone,
                       extra_headers=["Idempotency-Key: " + key])["item_id"]

    item = capture("delivery-url", {"source_type": "url", "url": "https://example.com/" + marker})
    text = capture("delivery-text", {"source_type": "text", "text": marker})
    inbox = f"{root}/clients/{laptop_id}/inbox"

    def send(item_id, target, key, status=202, jar=phone):
        return request("send", "POST", root + "/deliveries", status,
                       {"item_id": item_id, "target_client_id": target}, jar,
                       extra_headers=["Idempotency-Key: " + key])

    send(item, stranger_id, "foreign-client", status=404)
    for _ in range(30):
        first = send(item, laptop_id, "offline", status=(202, 503))
        if "delivery_id" in first:
            break
        time.sleep(0.25)
    else:
        raise AssertionError("Delivery did not connect to Content")
    send(item, stranger_id, "foreign-item", status=404, jar=stranger)
    assert send(item, laptop_id, "offline") == first
    send(text, laptop_id, "offline", status=409)
    delivery_id = first["delivery_id"]
    compose("restart", "--no-deps", "delivery")
    wait_ready("delivery")

    request("other account cannot read inbox", "GET", inbox, 404, jar=stranger)
    request("wrong target cannot acknowledge", "POST",
            f"{root}/clients/{phone_id}/inbox/{delivery_id}/ack", 404, jar=phone)
    rows = request("offline delivery survived restart", "GET", inbox, 200, jar=laptop)["deliveries"]
    assert len(rows) == 1 and rows[0]["delivery_id"] == delivery_id
    assert rows[0]["item_id"] == item and rows[0]["state"] == "pending"
    request("open original item", "GET", f"/api/v1/items/{item}", 200, jar=laptop)
    request("dismiss before receipt", "POST", f"{inbox}/{delivery_id}/dismiss", 409, jar=laptop)
    for _ in range(2):
        request("ack replay", "POST", f"{inbox}/{delivery_id}/ack", 204, jar=laptop)
    assert request("received inbox", "GET", inbox, 200, jar=laptop)["deliveries"][0]["state"] == "received"
    for _ in range(2):
        request("dismiss replay", "POST", f"{inbox}/{delivery_id}/dismiss", 204, jar=laptop)
    assert request("dismissed inbox", "GET", inbox, 200, jar=laptop)["deliveries"] == []
    request("item still accessible", "GET", f"/api/v1/items/{item}", 200, jar=laptop)

    send(text, laptop_id, "text")
    compose("stop", "content")
    request("Content offline", "GET", inbox, 503, jar=laptop)
    compose("start", "content")
    wait_ready("content")
    for _ in range(30):
        result = request("Content reconnecting", "GET", inbox, (200, 503), jar=laptop)
        if "deliveries" in result:
            break
        time.sleep(0.25)
    else:
        raise AssertionError("Delivery did not reconnect to Content")
    assert result["deliveries"][0]["source_type"] == "text"

    def await_cancellation(delivery_id):
        for _ in range(40):
            result = request("await persisted cancellation", "POST", f"{inbox}/{delivery_id}/ack",
                             (204, 409), jar=laptop)
            if result.get("code") == "INVALID_TRANSITION":
                return
            time.sleep(0.25)
        raise AssertionError("deleted delivery was not cancelled")

    deleted = send(item, laptop_id, "delete-after-send")["delivery_id"]
    request("delete source", "DELETE", f"/api/v1/items/{item}", 204, jar=phone)
    await_cancellation(deleted)
    live = request("deleted source hidden", "GET", inbox, 200, jar=laptop)["deliveries"]
    assert len(live) == 1 and live[0]["item_id"] == text
    assert send(item, laptop_id, "offline") == first

    missed = capture("delivery-missed-event", {"source_type": "text", "text": marker + "-missing"})
    missed_delivery = send(missed, laptop_id, "delete-during-outage")["delivery_id"]
    compose("stop", "kafka")
    request("delete while Kafka offline", "DELETE", f"/api/v1/items/{missed}", 204, jar=phone)
    live = request("hidden while Kafka offline", "GET", inbox, 200, jar=laptop)["deliveries"]
    assert all(entry["item_id"] != missed for entry in live)
    compose("restart", "--no-deps", "delivery")
    wait_ready("delivery")
    await_cancellation(missed_delivery)

    second_text = send(text, laptop_id, "inbox-page")["delivery_id"]
    page = request("first inbox page", "GET", inbox + "?limit=1", 200, jar=laptop)
    assert page["deliveries"][0]["delivery_id"] == second_text and page["next_cursor"]
    cursor = page["next_cursor"]
    next_page = request("continue signed inbox page", "GET", inbox + "?limit=1&cursor=" + cursor, 200, jar=laptop)
    assert next_page["deliveries"][0]["item_id"] == text and "next_cursor" not in next_page
    request("cursor bound to its client", "GET", f"{root}/clients/{phone_id}/inbox?cursor=" + cursor, 400, jar=phone)

    def event_path(client_id):
        return f"{root}/clients/{client_id}/events"

    def connect_stream(client_id, jar):
        cookies = http.cookiejar.MozillaCookieJar(jar)
        cookies.load(ignore_discard=True)
        access = next(cookie for cookie in cookies if cookie.name == "__Host-relay_access")
        opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPSHandler(context=ssl._create_unverified_context()),
        )
        subscribe = urllib.request.Request(
            origin + event_path(client_id), headers={"Cookie": f"{access.name}={access.value}"},
        )
        response = opener.open(subscribe, timeout=22)
        assert response.status == 200 and response.headers.get_content_type() == "text/event-stream"
        assert read_frame(response) == [": connected"]
        return response

    def pending_event(stream, delivery_id):
        event, data = read_frame(stream)
        assert event == "event: delivery_pending"
        assert json.loads(data.removeprefix("data: ")) == {"delivery_id": delivery_id}

    request("SSE requires access", "GET", event_path(phone_id), 401)
    request("SSE rejects another owner's client", "GET", event_path(phone_id), 404, jar=stranger)
    with connect_stream(phone_id, phone) as stream:
        assert read_frame(stream) == [": keepalive"]
        online_delivery = send(text, phone_id, "online-sse", jar=laptop)["delivery_id"]
        pending_event(stream, online_delivery)
    with connect_stream(phone_id, phone) as stream:
        pending_event(stream, online_delivery)
        request("ack SSE delivery", "POST", f"{root}/clients/{phone_id}/inbox/{online_delivery}/ack", 204, jar=phone)

    with connect_stream(laptop_id, laptop) as stream:
        request("revoke target", "DELETE", root + "/clients/" + laptop_id, 204, jar=phone)
        while frame := read_frame(stream):
            assert frame[0] == "event: delivery_pending"
    request("revoked client cannot subscribe", "GET", event_path(laptop_id), 404, jar=laptop)
    request("revoked inbox", "GET", inbox, 404, jar=laptop)
    send(text, laptop_id, "revoked", status=404)
    assert marker not in compose("logs", "--no-color", "delivery", "nginx")
    with connect_stream(phone_id, phone) as stream:
        compose("stop", "delivery")
        assert stream.readline() == b""
    print("HTTPS Delivery offline, reconciliation, online SSE, heartbeat, reconnect, revocation and shutdown passed", flush=True)
