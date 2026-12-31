using System.ComponentModel;
using System.Diagnostics;
using System.Text.RegularExpressions;

namespace Brewlet.Tool;

/// <summary>
/// Composes and runs the matching <c>brewlet</c> executable. Arguments go through an
/// argv list, never a shell, and the CLI's own output and exit status pass through.
/// </summary>
internal static partial class BrewletCli
{
    public static IReadOnlyList<string> BuildArguments(
        string image,
        string? store,
        IReadOnlyList<string> platforms,
        string launch,
        StagedLayers layers,
        string? result)
    {
        if (platforms.Count == 0)
        {
            throw new ProducerException("InvalidPlatform: at least one explicit --platform is required");
        }

        var arguments = new List<string> { "build", image };
        if (store is not null)
        {
            arguments.AddRange(["--store", store]);
        }

        foreach (var platform in platforms)
        {
            arguments.AddRange(["--platform", platform]);
        }

        arguments.AddRange(["--launch", launch]);
        if (layers.Dependencies is not null)
        {
            arguments.AddRange(["--layer", $"{layers.Dependencies}:{LaunchDescriptor.AppRoot}"]);
        }

        arguments.AddRange(["--layer", $"{layers.Application}:{LaunchDescriptor.AppRoot}"]);
        if (result is not null)
        {
            arguments.AddRange(["--result", result]);
        }

        return arguments;
    }

    /// <summary>
    /// Publishes the image <c>build</c> wrote, unchanged. With a named store,
    /// <c>--source</c> stops the CLI from falling back to another build in a shared layout.
    /// </summary>
    public static IReadOnlyList<string> PushArguments(string image, string? store, string? pushResult, bool insecure = false)
    {
        var arguments = new List<string> { "push", image };
        if (store is not null)
        {
            arguments.AddRange(["--store", store, "--source", image]);
        }

        if (pushResult is not null)
        {
            arguments.AddRange(["--push-result", pushResult]);
        }

        if (insecure)
        {
            arguments.Add("--insecure");
        }

        return arguments;
    }

    /// <summary>The layout <c>brewlet build</c> writes when no <c>--store</c> is given.</summary>
    public static string DefaultLayout(string image) =>
        Path.Combine(".brewlet", "images", UnsafeLayoutCharacters().Replace(image, "_"));

    public static void ValidatePlatform(string platform)
    {
        var parts = platform.Split('/');
        if (parts.Length is < 2 or > 3 || !parts.All(part => PlatformPart().IsMatch(part)))
        {
            throw new ProducerException($"InvalidPlatform: expected os/arch[/variant]: {platform}");
        }
    }

    public static int Run(string executable, IReadOnlyList<string> arguments, bool verbose, TextWriter log)
    {
        if (verbose)
        {
            log.WriteLine("Executing: " + string.Join(' ', new[] { executable }.Concat(arguments).Select(Quote)));
        }

        var start = new ProcessStartInfo(executable) { UseShellExecute = false };
        foreach (var argument in arguments)
        {
            start.ArgumentList.Add(argument);
        }

        try
        {
            using var process = Process.Start(start)
                ?? throw new ProducerException($"Could not start {executable}");
            process.WaitForExit();
            return process.ExitCode;
        }
        catch (Win32Exception missing)
        {
            throw new ProducerException(
                $"Could not run the brewlet CLI '{executable}' ({missing.Message}). Install the Brewlet CLI "
                + "that matches this tool's version, or pass its path with --executable.");
        }
    }

    private static string Quote(string argument) =>
        SafeArgument().IsMatch(argument) ? argument : "'" + argument.Replace("'", "'\\''") + "'";

    [GeneratedRegex("[^A-Za-z0-9._-]")]
    private static partial Regex UnsafeLayoutCharacters();

    [GeneratedRegex("^[a-z0-9][a-z0-9_.-]*$")]
    private static partial Regex PlatformPart();

    [GeneratedRegex("^[A-Za-z0-9_@%+=:,./-]+$")]
    private static partial Regex SafeArgument();
}
