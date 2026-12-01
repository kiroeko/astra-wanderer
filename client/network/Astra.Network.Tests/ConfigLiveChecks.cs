using System.Net.Http.Headers;
using System.Net.Http.Json;
using System.Text.Json;
using Astra.Network;

internal static class ConfigLiveChecks
{
    private static readonly JsonSerializerOptions ReceiptJson = new(JsonSerializerDefaults.Web)
    {
        PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower
    };

    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(15));
        var stop = timeout.Token;
        var key = $"sdk-live-{Guid.NewGuid():N}";
        var unwatchedKey = $"unwatched-{Guid.NewGuid():N}";
        using var player = new BackendClient(worker);
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await player.RegisterAsync(username, "Config watcher", password, stop: stop);
        await player.LoginAsync(username, password, stop);
        using var writer = new HttpClient { BaseAddress = new Uri(entry) };
        writer.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer",
            Environment.GetEnvironmentVariable("ASTRA_TEST_OPERATOR_ACCESS") ?? throw new InvalidOperationException("Missing test operator session."));

        await using (var stream = player.ConfigsLiveAsync([key], stop).GetAsyncEnumerator())
        {
            var initial = await ReadAsync(stream, key);
            if (!initial.Snapshot || initial.Release is not null)
                throw new InvalidOperationException("An unpublished config must open with the missing snapshot.");

            var first = await PublishAsync(writer, key, 4, null, stop);
            await PublishAsync(writer, unwatchedKey, 999, null, stop);
            var changed = await ReadAsync(stream, key);
            if (changed.Snapshot || changed.Release?.Id != first.Id || changed.Release.Value.GetProperty("value").GetInt32() != 4)
                throw new InvalidOperationException("Publication on the other host did not reach this configured key.");

            // Use immediate publication receipts to sample the same PostgreSQL
            // clock that decides when a release is active.
            var effective = first.EffectiveAt.AddSeconds(3);
            var delayed = await PublishAsync(writer, key, 9, effective, stop);
            var before = await PublishAsync(writer, unwatchedKey, 999, null, stop);
            if (before.EffectiveAt >= effective)
                throw new InvalidOperationException("The fixture missed the interval before the scheduled release.");
            if ((await player.ConfigAsync(key, stop)).Id != first.Id)
                throw new InvalidOperationException("A scheduled release became readable early.");
            changed = await ReadAsync(stream, key);
            var after = await PublishAsync(writer, unwatchedKey, 999, null, stop);
            if (changed is not { Snapshot: false, Release: { } active } || active.Id != delayed.Id ||
                active.EffectiveAt != effective || active.Value.GetProperty("value").GetInt32() != 9 ||
                after.EffectiveAt < effective)
                throw new InvalidOperationException($"Scheduled release {delayed.Id} at {effective:O} yielded " +
                    $"{changed.Release?.Id ?? "<none>"} at {changed.Release?.EffectiveAt:O} " +
                    $"with the database clock at {after.EffectiveAt:O} (snapshot={changed.Snapshot}).");

            var page = await player.ConfigsAsync("sdk-live", 8, stop);
            if (!page.Items.Any(release => release.Key == key && release.Id == delayed.Id))
                throw new InvalidOperationException("The account's config page did not contain the active release.");

            using var reset = new HttpRequestMessage(HttpMethod.Delete, $"/v1/admin/configs/{key}");
            reset.Headers.Add("Idempotency-Key", Guid.NewGuid().ToString("N"));
            using var resetResponse = await writer.SendAsync(reset, stop);
            resetResponse.EnsureSuccessStatusCode();
            changed = await ReadAsync(stream, key);
            if (changed.Snapshot || changed.Release is not null)
                throw new InvalidOperationException("Reset of a free-form key must publish a missing value.");
        }

        await using var reopened = player.ConfigsLiveAsync([key], stop).GetAsyncEnumerator();
        var recovered = await ReadAsync(reopened, key);
        if (!recovered.Snapshot || recovered.Release is not null)
            throw new InvalidOperationException("Resubscription did not load the current config snapshot.");
        Console.WriteLine("C# per-key config subscriptions, scheduled visibility, reset, paging and reconnect verified across hosts.");
    }

    private static async Task<BackendConfigUpdate> ReadAsync(IAsyncEnumerator<BackendConfigUpdate> stream, string key)
    {
        if (!await stream.MoveNextAsync() || stream.Current.Key != key)
            throw new InvalidOperationException($"Expected a configuration event for {key}.");
        return stream.Current;
    }

    private static async Task<BackendConfig> PublishAsync(HttpClient client, string key, int value,
        DateTimeOffset? effectiveAt, CancellationToken stop)
    {
        using var request = new HttpRequestMessage(HttpMethod.Post, "/v1/admin/configs");
        request.Headers.Add("Idempotency-Key", Guid.NewGuid().ToString("N"));
        request.Content = JsonContent.Create(new { key, effective_at = effectiveAt, rollout_percent = 100, value = new { value } });
        using var response = await client.SendAsync(request, stop);
        response.EnsureSuccessStatusCode();
        return await response.Content.ReadFromJsonAsync<BackendConfig>(ReceiptJson, stop)
            ?? throw new InvalidOperationException("Missing configuration receipt.");
    }
}
