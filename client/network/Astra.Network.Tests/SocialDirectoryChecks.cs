using System.Text.Json;
using Astra.Network;

internal static class SocialDirectoryChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(12));
        var stop = timeout.Token;
        using var viewer = new BackendClient(entry);
        using var mutual = new BackendClient(worker);
        using var candidate = new BackendClient(entry);
        using var other = new BackendClient(worker);
        var viewerId = await LoginAsync(viewer, "Directory viewer", stop);
        var mutualId = await LoginAsync(mutual, "Directory mutual", stop);
        var candidateId = await LoginAsync(candidate, "Directory candidate", stop);
        var otherId = await LoginAsync(other, "Directory other", stop);

        await viewer.RequestFriendsAsync([mutualId, mutualId], stop);
        var incoming = (await mutual.SocialRelationsAsync("incoming", stop: stop)).Relations.Single();
        if (incoming.Account.Id != viewerId || incoming.RequestId is null || incoming.CreatedAt == default ||
            incoming.Account.Online || incoming.Metadata is not null)
            throw new InvalidOperationException("The cross-host relationship row did not round-trip its public fields.");
        await mutual.AcceptFriendAsync(viewerId, stop);
        await viewer.SetFriendMetadataAsync(mutualId, JsonSerializer.SerializeToElement(new { obsolete = true }), stop);
        await mutual.SetFriendMetadataAsync(viewerId, JsonSerializer.SerializeToElement(new { alias = "mutual" }), stop);
        await viewer.SetFriendMetadataAsync(mutualId,
            JsonSerializer.SerializeToElement(new { alias = "viewer", sequence = 9_007_199_254_740_993L }), stop);
        var own = (await viewer.SocialRelationsAsync("friend", stop: stop)).Relations.Single();
        var reverse = (await mutual.SocialRelationsAsync("friend", stop: stop)).Relations.Single();
        if (own.Metadata is not { } ownerMetadata || ownerMetadata.TryGetProperty("obsolete", out _) ||
            ownerMetadata.GetProperty("alias").GetString() != "viewer" ||
            ownerMetadata.GetProperty("sequence").GetInt64() != 9_007_199_254_740_993L ||
            reverse.Metadata is not { } peerMetadata || peerMetadata.GetProperty("alias").GetString() != "mutual" ||
            peerMetadata.TryGetProperty("sequence", out _))
            throw new InvalidOperationException("The two owners' private friendship metadata was not isolated and replaced.");
        await mutual.RequestFriendsAsync([candidateId, otherId], stop);
        await candidate.AcceptFriendAsync(mutualId, stop);
        await other.AcceptFriendAsync(mutualId, stop);
        var first = await viewer.FriendSuggestionsAsync(limit: 1, stop: stop);
        if (first.Suggestions.Length != 1 || first.NextCursor is not { } cursor)
            throw new InvalidOperationException("The suggestion list did not expose continuation.");
        var second = await viewer.FriendSuggestionsAsync(cursor, limit: 1, stop);
        if (second.NextCursor is not null || second.Suggestions.Length != 1 ||
            !first.Suggestions.Concat(second.Suggestions).Select(item => item.Id).ToHashSet().SetEquals([candidateId, otherId]))
            throw new InvalidOperationException("The suggestion pages dropped or repeated a two-hop candidate.");

        await viewer.BlockAccountsAsync([candidateId, otherId], stop);
        var blocked = (await viewer.SocialRelationsAsync("blocked", stop: stop)).Relations;
        if ((await viewer.FriendSuggestionsAsync(stop: stop)).Suggestions.Length != 0 ||
            blocked.Length != 2 || blocked.Any(item => item.Metadata is not null))
            throw new InvalidOperationException("A blocked account remained visible as a suggestion.");

        var publicProfiles = await viewer.LookupPublicAccountsAsync([candidateId, mutualId, viewerId, mutualId, otherId], stop);
        var fromBlocked = await candidate.LookupPublicAccountsAsync([viewerId], stop);
        if (!publicProfiles.Select(account => account.Id).SequenceEqual([mutualId, viewerId]) ||
            publicProfiles[0].DisplayName != "Directory mutual" || fromBlocked.Length != 0)
            throw new InvalidOperationException("Batch profile lookup did not preserve public projections, order and block visibility across hosts.");

        await mutual.FollowPresenceAsync(viewerId, stop);
        await viewer.RemoveFriendsAsync([mutualId], stop);
        if ((await mutual.SocialRelationsAsync("friend", stop: stop)).Relations.Any(item => item.Account.Id == viewerId) ||
            (await mutual.FollowedPresenceAsync(stop)).Any(account => account.AccountId == viewerId))
            throw new InvalidOperationException("Batch removal did not clean up the reciprocal relationship and presence follow.");
        Console.WriteLine("C# SDK social pages, private friend metadata, two-hop discovery and batch profile lookup verified across hosts.");
    }

    private static async Task<string> LoginAsync(BackendClient client, string displayName, CancellationToken stop)
    {
        var email = $"social-sdk-{Guid.NewGuid():N}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await client.RegisterAsync(email, displayName, password, stop);
        await client.LoginAsync(email, password, stop);
        return client.Session!.Id;
    }
}
