using System.Text;
using System.Text.Encodings.Web;
using System.Text.Json;

namespace Brewlet.Tool;

/// <summary>
/// Writes the version-1 launch descriptor for a framework-dependent application. The
/// runtime image's ENTRYPOINT (<c>/usr/bin/dotnet</c> in Microsoft's runtime images)
/// prefixes argv, so by default <c>command</c> is empty and <c>args</c> starts with the
/// entry assembly. The brewlet CLI validates the descriptor again when it builds.
/// </summary>
internal static class LaunchDescriptor
{
    public const string AppRoot = "/app";

    public static string Write(string entryAssembly, ProcessOptions options, string output)
    {
        Validate(options);
        var path = Path.Combine(output, "launch.json");
        using (var stream = File.Create(path))
        using (var json = new Utf8JsonWriter(stream, new JsonWriterOptions { Indented = true, Encoder = JavaScriptEncoder.UnsafeRelaxedJsonEscaping }))
        {
            json.WriteStartObject();
            json.WriteNumber("schemaVersion", 1);
            json.WriteStartObject("process");
            WriteStrings(json, "command", options.Command);
            WriteStrings(json, "args", [$"{AppRoot}/{entryAssembly}", .. options.Arguments]);
            json.WriteString("workingDir", options.WorkingDirectory);
            if (options.Environment.Count > 0)
            {
                json.WriteStartArray("env");
                foreach (var (name, value) in options.Environment)
                {
                    json.WriteStartObject();
                    json.WriteString("name", name);
                    json.WriteString("value", value);
                    json.WriteEndObject();
                }

                json.WriteEndArray();
            }

            json.WriteEndObject();
            json.WriteEndObject();
        }

        File.AppendAllText(path, "\n", Encoding.UTF8);
        return path;
    }

    /// <summary>Checks a hand-written descriptor is a JSON object before the CLI judges its contract.</summary>
    public static string Existing(string path)
    {
        var full = Path.GetFullPath(path);
        var info = new FileInfo(full);
        if (!info.Exists || info.LinkTarget is not null)
        {
            throw new ProducerException($"--launch must name a regular, non-symlink file: {path}");
        }

        try
        {
            using var document = JsonDocument.Parse(File.ReadAllBytes(full));
            if (document.RootElement.ValueKind != JsonValueKind.Object)
            {
                throw new ProducerException($"InvalidLaunchConfig: {path} is not a JSON object");
            }
        }
        catch (JsonException invalid)
        {
            throw new ProducerException($"InvalidLaunchConfig: {path}: {invalid.Message}");
        }

        return full;
    }

    /// <summary>Parses repeated <c>NAME=VALUE</c> options, keeping their order.</summary>
    public static IReadOnlyList<KeyValuePair<string, string>> ParseEnvironment(IEnumerable<string> entries) =>
        entries.Select(entry =>
        {
            var separator = entry.IndexOf('=', StringComparison.Ordinal);
            if (separator <= 0)
            {
                throw new ProducerException($"--env takes NAME=VALUE: {entry}");
            }

            return new KeyValuePair<string, string>(entry[..separator], entry[(separator + 1)..]);
        }).ToArray();

    private static void Validate(ProcessOptions options)
    {
        if (!options.WorkingDirectory.StartsWith('/'))
        {
            throw new ProducerException($"InvalidLaunchConfig: workingDir must be absolute: {options.WorkingDirectory}");
        }

        var seen = new HashSet<string>(StringComparer.Ordinal);
        foreach (var (name, value) in options.Environment)
        {
            // The CLI's own rule (pkg/artifact/launch.go): a name, never PATH, without '=' or NUL.
            if (name.Length == 0 || name.Contains('=') || name.Contains('\0') || value.Contains('\0'))
            {
                throw new ProducerException($"InvalidLaunchConfig: invalid environment entry '{name}'");
            }

            if (name == "PATH")
            {
                throw new ProducerException("InvalidLaunchConfig: PATH belongs to the runtime image");
            }

            if (!seen.Add(name))
            {
                throw new ProducerException($"InvalidLaunchConfig: duplicate environment name '{name}'");
            }
        }
    }

    private static void WriteStrings(Utf8JsonWriter json, string name, IEnumerable<string> values)
    {
        json.WriteStartArray(name);
        foreach (var value in values)
        {
            json.WriteStringValue(value);
        }

        json.WriteEndArray();
    }
}
