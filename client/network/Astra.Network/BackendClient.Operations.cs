namespace Astra.Network;

public sealed partial class BackendClient
{
    /// <summary>Invokes a player RPC registered by the server for this application.</summary>
    public Task<TResponse> CallRpcAsync<TRequest, TResponse>(string id, TRequest input, CancellationToken stop = default)
        where TRequest : notnull
    {
        ArgumentException.ThrowIfNullOrWhiteSpace(id);
        ArgumentNullException.ThrowIfNull(input);
        return AuthorizedAsync<TResponse>(HttpMethod.Post, $"v1/rpc/{Uri.EscapeDataString(id)}", input, stop);
    }
}
