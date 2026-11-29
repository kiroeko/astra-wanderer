namespace Astra.Network;

public sealed record BackendPurchase(string Provider, string OrderId, string CharacterId, string Product, long Gold, BackendItem Item);

public sealed record BackendSubscription(string Provider, string SubscriptionId, string AccountId, string Product,
    string Currency, string Amount, string Entitlement, string Status, string BillingStatus, bool Entitled,
    DateTimeOffset? CurrentPeriodStart, DateTimeOffset? CurrentPeriodEnd, DateTimeOffset UpdatedAt, DateTimeOffset CreatedAt);

public sealed record BackendSubscriptionPage(BackendSubscription[] Subscriptions, string? Next);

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

    public Task<BackendSubscriptionPage> ListSubscriptionsAsync(string provider = "", string status = "",
        string after = "", int limit = 32, CancellationToken stop = default) =>
        AuthorizedAsync<BackendSubscriptionPage>(HttpMethod.Get, $"v1/subscriptions?limit={limit}" +
            $"&provider={Uri.EscapeDataString(provider)}&status={Uri.EscapeDataString(status)}&after={Uri.EscapeDataString(after)}", null, stop);

    public Task<BackendSubscription> SyncSubscriptionAsync(string provider, string subscription, CancellationToken stop = default) =>
        AuthorizedAsync<BackendSubscription>(HttpMethod.Post, SubscriptionPath(provider, subscription) + "/sync", null, stop);

    public Task<BackendSubscription> CancelSubscriptionAsync(string provider, string subscription, CancellationToken stop = default) =>
        AuthorizedAsync<BackendSubscription>(HttpMethod.Post, SubscriptionPath(provider, subscription) + "/cancel", null, stop);

    private static string SubscriptionPath(string provider, string subscription) =>
        $"v1/platforms/{Uri.EscapeDataString(provider)}/subscriptions/{Uri.EscapeDataString(subscription)}";
}
