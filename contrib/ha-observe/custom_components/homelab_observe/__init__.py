"""An explicitly enabled, one-path HA projection. No normal HA API token."""
import asyncio
import json
from pathlib import Path
from time import time

from aiohttp import web
from homeassistant.const import EVENT_HOMEASSISTANT_STOP
from homeassistant.helpers import area_registry, config_validation, device_registry, entity_registry

from . import listener, policy

DOMAIN = "homelab_observe"
CONFIG_SCHEMA = config_validation.empty_config_schema(DOMAIN)


async def async_setup(hass, config):
    if DOMAIN not in config:
        return True
    folder = Path(hass.config.path(DOMAIN))
    try:
        settings = await hass.async_add_executor_job(listener.prepare, folder)
    except Exception:
        return False
    if not settings:
        return True
    p, identity, tls = settings
    closed = False

    async def valid():
        try:
            return (not closed and time() < p["expires"] and
                    await hass.async_add_executor_job(listener.stamp, folder) == identity)
        except Exception:
            return False

    async def serve(request):
        nonlocal closed
        headers = {"Cache-Control": "private, no-store", "X-Content-Type-Options": "nosniff"}
        if not policy.allowed(request, p, time()):
            return web.Response(status=403, headers=headers)
        if not await valid():
            closed = True
            return web.Response(status=503, headers=headers)
        try:
            data = policy.snapshot(p, time(), area_registry.async_get(hass),
                                   entity_registry.async_get(hass),
                                   device_registry.async_get(hass), hass.states)
            raw = json.dumps(data, ensure_ascii=False, separators=(",", ":"), allow_nan=False).encode()
            policy.require(0 < len(raw) <= 65536)
        except Exception:
            return web.Response(status=503, headers=headers)
        return web.Response(body=raw, headers=headers, content_type="application/json")

    app = web.Application(client_max_size=1)
    app.router.add_route("*", "/{path:.*}", serve)
    runner = web.AppRunner(app, access_log=None, keepalive_timeout=1, shutdown_timeout=4)
    try:
        await runner.setup()
        site = web.TCPSite(runner, host=p["bind"], port=p["port"], ssl_context=tls)
        await site.start()
    except Exception:
        await runner.cleanup()
        return False

    async def watch():
        nonlocal closed
        try:
            while await valid():
                await asyncio.sleep(2)
        finally:
            closed = True
            await runner.cleanup()

    task = hass.async_create_background_task(watch(), "HomeLab Observe TLS")

    async def stop(_event):
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)

    hass.bus.async_listen_once(EVENT_HOMEASSISTANT_STOP, stop)
    return True
