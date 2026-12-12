<?php

/*
 * maestro's plugin shim: Composer\Repository\RootPackageRepository,
 * reimplemented with the pinned Composer's behaviour (docs/PLUGINS.md §4.6).
 * See ArrayRepository.
 * Written for PHP 7.2.5 to 8.5.
 */

namespace Composer\Repository;

use Composer\Package\RootPackageInterface;
use Maestro\Shim\Remote;
use Maestro\Shim\Rpc;

class RootPackageRepository extends ArrayRepository
{
    public function __construct(RootPackageInterface $package)
    {
        parent::__construct([$package]);
    }

    public function getRepoName(): string
    {
        if (Remote::owned($this)) {
            return Rpc::call('repo.getRepoName', [$this]);
        }

        return 'root package repo';
    }
}
