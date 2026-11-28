using System.Text.Json;

namespace Astra.Network;

public sealed record BackendStorageObject(string Collection, string OwnerId, string Key, uint FormatVersion, string Revision, JsonElement Value);
public sealed record BackendStoragePosition(string OwnerId, string Key);
public sealed record BackendStorageResults(BackendStorageObject[] Objects, BackendStoragePosition? Next);
public sealed record BackendStoragePage(BackendStorageObject[] Objects, string? NextKey);
public sealed record BackendStorageQuery(string Index, JsonElement? Value = null, double? Min = null, double? Max = null,
    int Limit = 32, BackendStoragePosition? After = null);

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
