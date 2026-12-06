"""Owner access to the device assistant model settings and runtime."""
from typing import Any

from decklabctl import ClientError

from ..station_defaults import model_url


OWNER_TOOLS = frozenset({
    'get_device_agent_runtime', 'retry_device_agent_runtime', 'check_device_agent_model',
    'configure_device_agent_model_endpoint',
})


class DeviceAgentModelAccess:
    def __init__(self, client):
        self.client = client

    def runtime(self, retry=False, token=None):
        client = self.client(token)
        if retry:
            return client.request('/api/device-agent/runtime', payload={}, exact_payload=True)
        return client.request('/api/device-agent')

    def check(self, token=None):
        return self.client(token).request('/api/device-agent/check', timeout=35, payload={}, exact_payload=True)

    def configure_endpoint(self, url, expected_url, token=None):
        try:
            payload = {'url': model_url(url), 'expected_url': model_url(expected_url)}
        except ValueError as error:
            raise ClientError('Use a valid HTTPS model URL and the saved URL from get_device_agent_runtime') from error
        client = self.client(token)
        try:
            return client.request('/api/device-agent/config', payload=payload, exact_payload=True)
        except ClientError as error:
            if error.status is not None and error.status < 500 and error.status != 408:
                raise
        # A lost response may follow a successful save. Read the saved address
        # without submitting the save a second time.
        try:
            observed = client.request('/api/device-agent')
            if observed.get('url') == payload['url'] and observed.get('configured') is True:
                return observed
        except ClientError:
            pass
        raise ClientError('Model endpoint change could not be confirmed. Read get_device_agent_runtime before trying again.',
                          code='model-endpoint-unconfirmed')


def register_device_agent_model_tools(server, access, Context, write, staging, owner_call):
    @server.tool(annotations=staging, structured_output=True)
    def get_device_agent_runtime(ctx: Context) -> dict[str, Any]:
        """Read the station's device assistant configuration and status, as opening its Web panel does. This may prepare the configured runtime. The API key is never returned."""
        return owner_call(ctx, access.runtime)

    @server.tool(annotations=staging, structured_output=True)
    def retry_device_agent_runtime(ctx: Context) -> dict[str, Any]:
        """Request preparation again using the station's saved device assistant configuration, as in the Web panel."""
        return owner_call(ctx, access.runtime, retry=True)

    @server.tool(annotations=staging, structured_output=True)
    def check_device_agent_model(ctx: Context) -> dict[str, Any]:
        """Owner only. Test image understanding and tool calling using the station's saved device assistant model and a built-in sample. The check calls the configured provider and uses no board data."""
        return owner_call(ctx, access.check)

    @server.tool(annotations=write, structured_output=True)
    def configure_device_agent_model_endpoint(url: str, expected_url: str, ctx: Context) -> dict[str, Any]:
        """Change the saved path of the device assistant's HTTPS model endpoint using its station credential. Use the current URL from get_device_agent_runtime as expected_url. The host and port must match; enter a new provider's credential in the Web settings. Returns the same saved state as the Web panel."""
        return owner_call(ctx, access.configure_endpoint, url=url, expected_url=expected_url)
