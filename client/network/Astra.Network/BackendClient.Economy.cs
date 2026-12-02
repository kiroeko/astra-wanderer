using System.Text.Json.Serialization;

namespace Astra.Network;

public sealed record BackendItem(string Key, long Quantity);
public sealed record BackendInventory([property: JsonRequired] IReadOnlyDictionary<string, ulong> Currencies, BackendItem[] Items)
{
    public ulong CurrencyBalance(string key) => Currencies.GetValueOrDefault(key);
}
public sealed record BackendReward(string ResultId, string Mode, long Gold, BackendItem Item, DateTimeOffset At);
public sealed record BackendTrade(string Id, string SellerId, string BuyerId, BackendItem Item, long Price,
    string Status, DateTimeOffset ExpiresAt);

public sealed partial class BackendClient
{
    public Task<BackendInventory> InventoryAsync(string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendInventory>(HttpMethod.Get, $"v1/characters/{Uri.EscapeDataString(character)}/inventory", null, stop);

    public Task<BackendReward[]> RewardsAsync(string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendReward[]>(HttpMethod.Get, $"v1/characters/{Uri.EscapeDataString(character)}/rewards", null, stop);

    public Task<BackendTrade[]> TradesAsync(string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTrade[]>(HttpMethod.Get, $"v1/characters/{Uri.EscapeDataString(character)}/trades", null, stop);

    public Task<BackendTrade> OfferTradeAsync(string character, string buyer, BackendItem item, long price,
        string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTrade>(HttpMethod.Post, $"v1/characters/{Uri.EscapeDataString(character)}/trades",
            new { BuyerId = buyer, Item = item, Price = price }, stop, requestId);

    public Task<BackendTrade> AcceptTradeAsync(string trade, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTrade>(HttpMethod.Post, $"v1/trades/{Uri.EscapeDataString(trade)}/accept", null, stop);

    public Task<BackendTrade> CancelTradeAsync(string trade, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTrade>(HttpMethod.Delete, $"v1/trades/{Uri.EscapeDataString(trade)}", null, stop);
}
