namespace Astra.Network;

public sealed record BackendPurchase(string Provider, string OrderId, string CharacterId, string Product, long Gold, BackendItem Item);

public sealed partial class BackendClient
{
    public async Task LoginPlatformAsync(string provider, string ticket, CancellationToken stop = default)
    {
        await _sessionLock.WaitAsync(stop);
        try
        {
            Session = await SendAsync<BackendSession>(HttpMethod.Post, $"v1/platforms/{Uri.EscapeDataString(provider)}/sessions",
                new { Ticket = ticket }, null, stop);
        }
        finally { _sessionLock.Release(); }
    }

    public async Task LinkPlatformAsync(string provider, string ticket, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Put, $"v1/platforms/{Uri.EscapeDataString(provider)}/identity", new { Ticket = ticket }, stop);

    public async Task UnlinkPlatformAsync(string provider, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, $"v1/platforms/{Uri.EscapeDataString(provider)}/identity", null, stop);

    public Task<BackendPurchase> RedeemPlatformPurchaseAsync(string provider, string order, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPurchase>(HttpMethod.Post, $"v1/platforms/{Uri.EscapeDataString(provider)}/purchases",
            new { OrderId = order, CharacterId = character }, stop);
}
