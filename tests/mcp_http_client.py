"""Run the official client against the worker's HTTP application without opening a port."""
from contextlib import asynccontextmanager


@asynccontextmanager
async def mcp_client(control_url, token, *, mode='auto', adapter=None):
    from mcp import Client
    from mcp.client.streamable_http import streamable_http_client
    import httpx2
    from decklab_mcp import Settings, create_http_app

    app = create_http_app(Settings(control_url), adapter=adapter)
    async with app.router.lifespan_context(app):
        async with httpx2.AsyncClient(transport=httpx2.ASGITransport(app=app),
                                      headers={'Authorization': 'Bearer ' + token}) as http:
            async with Client(streamable_http_client('http://127.0.0.1:8899/mcp', http_client=http),
                              mode=mode) as client:
                yield client
