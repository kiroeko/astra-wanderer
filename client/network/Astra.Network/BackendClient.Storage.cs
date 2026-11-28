using System.Text.Json;

namespace Astra.Network;

public sealed record BackendStorageObject(string Collection, string OwnerId, string Key, uint FormatVersion, string Revision, JsonElement Value);
public sealed record BackendStorageResults(BackendStorageObject[] Objects, string? Next);
public sealed record BackendStoragePage(BackendStorageObject[] Objects, string? NextKey);
/// <summary>Matches an indexed scalar exactly, by an inclusive numeric range, or by presence when operands are omitted.</summary>
public sealed record BackendStorageCondition(string Index, JsonElement? Value = null, JsonElement? Min = null, JsonElement? Max = null);

/// <summary>Sorts on a declared index. Objects without a projected value sort last.</summary>
public sealed record BackendStorageOrder(string Index, bool Descending = false);

/// <summary>
/// Requires all conditions in <paramref name="All"/> and, when supplied, at least one in <paramref name="Any"/>.
/// The optional <paramref name="Index"/> and its operands add a required condition.
/// Pass the opaque <see cref="BackendStorageResults.Next"/> as <paramref name="After"/> with the same scope and query.
/// </summary>
public sealed record BackendStorageQuery(string Index = "", JsonElement? Value = null, JsonElement? Min = null, JsonElement? Max = null,
    int Limit = 32, string? After = null, BackendStorageCondition[]? All = null, BackendStorageCondition[]? Any = null,
    BackendStorageOrder[]? Order = null);

public sealed partial class BackendClient
{
    public Task<BackendStorageObject> WriteStorageAsync(string collection, string key, JsonElement value, string? revision = null,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendStorageObject>(HttpMethod.Put, StoragePath(collection, key),
            new { Value = value, Revision = revision }, stop);

    public Task<BackendStorageObject> ReadStorageAsync(string collection, string key, string? ownerId = null, CancellationToken stop = default) =>
        AuthorizedAsync<BackendStorageObject>(HttpMethod.Get, StoragePath(collection, key) + StorageOwner(ownerId), null, stop);

    public Task<BackendStoragePage> ListStorageAsync(string collection, string? ownerId = null, string after = "", int limit = 32,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendStoragePage>(HttpMethod.Get, $"v1/storage/{Uri.EscapeDataString(collection)}?limit={limit}" +
            $"&after={Uri.EscapeDataString(after)}&owner_id={Uri.EscapeDataString(ownerId ?? "")}", null, stop);

    public async Task DeleteStorageAsync(string collection, string key, string revision, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, StoragePath(collection, key) + $"?revision={Uri.EscapeDataString(revision)}", null, stop);

    /// <summary>Search the caller's objects by default. Use ownerId "*" to search a public collection across owners.</summary>
    public Task<BackendStorageResults> SearchStorageAsync(string collection, BackendStorageQuery query, string? ownerId = null,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendStorageResults>(HttpMethod.Post, StoragePath(collection, "query") + StorageOwner(ownerId), query, stop);

    private static string StoragePath(string collection, string key) =>
        $"v1/storage/{Uri.EscapeDataString(collection)}/{Uri.EscapeDataString(key)}";

    private static string StorageOwner(string? ownerId) => ownerId == null ? "" : $"?owner_id={Uri.EscapeDataString(ownerId)}";
}
