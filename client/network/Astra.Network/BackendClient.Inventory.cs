using System.Globalization;

namespace Astra.Network;

public sealed record BackendStock(string Key, long Quantity, string Category, bool Protected);
public sealed record BackendInventoryEquipment(string Id, string Item, string Category, int Level);
public sealed record BackendCategoryUse(int Used, int Limit);
public sealed record BackendBackpack(IReadOnlyDictionary<string, ulong> Currencies, BackendStock[] Items,
    BackendInventoryEquipment[] Equipment, IReadOnlyDictionary<string, BackendCategoryUse> Categories);
public sealed record BackendMailAttachment(string Category, string Key, ulong Quantity, DateTimeOffset? ExpiresAt);
public sealed record BackendInventoryMail(long Id, string Source, DateTimeOffset SentAt, BackendMailAttachment[] Attachments);
public sealed record BackendMailClaim(BackendItem[]? Items, IReadOnlyDictionary<string, ulong>? Currencies,
    BackendMailAttachment[]? Remaining);
public sealed record BackendDelivery(BackendItem[]? Items, IReadOnlyDictionary<string, ulong>? Currencies,
    BackendMailAttachment[]? Mailed = null, long? MailId = null);
public sealed record BackendDestroyStock(string? Item = null, long Quantity = 0, string? Equipment = null);

public sealed partial class BackendClient
{
    public Task<BackendBackpack> BackpackAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendBackpack>(HttpMethod.Get, "v1/player-save/inventory", null, stop);

    public Task<BackendDestroyStock> DestroyStockAsync(BackendDestroyStock selection, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendDestroyStock>(HttpMethod.Post,
        "v1/player-save/inventory/destroy", selection, stop, requestId);

    public Task<BackendInventoryMail[]> InventoryMailAsync(long before = 0, CancellationToken stop = default) =>
        AuthorizedAsync<BackendInventoryMail[]>(HttpMethod.Get, before == 0 ? "v1/player-save/mail" :
            $"v1/player-save/mail?before={before.ToString(CultureInfo.InvariantCulture)}", null, stop);

    private static string InventoryMailPath(long id) => $"v1/player-save/mail/{id.ToString(CultureInfo.InvariantCulture)}";

    public Task<BackendMailClaim> ClaimInventoryMailAsync(long mail, string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendMailClaim>(HttpMethod.Post, InventoryMailPath(mail) + "/claim", null, stop, requestId);

    public async Task DeleteInventoryMailAsync(long mail, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, InventoryMailPath(mail), null, stop);
}
